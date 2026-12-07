-- duck.nvim: thin client for the duck daemon. All logic lives in the daemon;
-- this module forwards editor events and shows what comes back.
local client = require('duck.client')
local ui = require('duck.ui')

local M = {}

local config = {
  cmd = 'duck', -- the duck binary
  keymaps = true, -- <leader>da ask, <leader>dw write
  notify_blockers = false, -- secrets always interrupt; set true to also pop up blockers
}

local ns = vim.api.nvim_create_namespace('duck')
local holes_ns = vim.api.nvim_create_namespace('duck_holes')
local HOLE = '🦆 YOUR TURN'
local inbox = { items = {}, volume = 'normal' }
local did_setup = false

local severity = {
  blocker = vim.diagnostic.severity.WARN,
  should_fix = vim.diagnostic.severity.INFO,
  consider = vim.diagnostic.severity.HINT,
}

local function rel(buf)
  local name = vim.api.nvim_buf_get_name(buf)
  local root = client.root()
  if name == '' or not root or name:sub(1, #root + 1) ~= root .. '/' then
    return nil
  end
  return name:sub(#root + 2)
end

-- Inbox items with a location show as diagnostics in the duck namespace.
local function refresh_diagnostics()
  local by_file = {}
  for _, it in ipairs(inbox.items) do
    if it.file and it.file ~= '' then
      by_file[it.file] = by_file[it.file] or {}
      table.insert(by_file[it.file], {
        lnum = math.max((it.line or 1) - 1, 0),
        col = 0,
        severity = severity[it.severity] or vim.diagnostic.severity.HINT,
        message = string.format('#%d %s: %s', it.id, it.title, it.body or ''),
        source = 'duck',
      })
    end
  end
  for _, buf in ipairs(vim.api.nvim_list_bufs()) do
    if vim.api.nvim_buf_is_loaded(buf) then
      local r = rel(buf)
      local diags = r and by_file[r] or {}
      local count = vim.api.nvim_buf_line_count(buf)
      for _, d in ipairs(diags) do
        d.lnum = math.min(d.lnum, count - 1)
      end
      vim.diagnostic.set(ns, buf, diags)
    end
  end
end

-- Holes are diagnostics too, so ]d jumps between them.
local function refresh_holes(buf)
  if not vim.api.nvim_buf_is_loaded(buf) or vim.bo[buf].buftype ~= '' then
    return
  end
  local diags = {}
  for i, line in ipairs(vim.api.nvim_buf_get_lines(buf, 0, -1, false)) do
    local col = line:find(HOLE, 1, true)
    if col then
      table.insert(diags, {
        lnum = i - 1,
        col = col - 1,
        severity = vim.diagnostic.severity.INFO,
        message = vim.trim(line:sub(col)),
        source = 'duck',
      })
    end
  end
  vim.diagnostic.set(holes_ns, buf, diags)
end

local function on_inbox(ev)
  inbox.items = ev.items or {}
  inbox.volume = ev.volume or inbox.volume
  refresh_diagnostics()
  local new = ev.new
  if new and (new.interrupt or (config.notify_blockers and new.severity == 'blocker')) then
    vim.notify('🦆 ' .. new.title .. '\n' .. (new.body or ''), vim.log.levels.WARN)
  end
  vim.cmd('redrawstatus')
end

local function subscribe()
  client.request('subscribe', nil, function(msg)
    if msg.event == 'inbox' and msg.result then
      on_inbox(msg.result)
    end
  end)
  local open = {}
  for _, buf in ipairs(vim.api.nvim_list_bufs()) do
    if vim.bo[buf].buflisted and vim.api.nvim_buf_get_name(buf) ~= '' then
      table.insert(open, vim.api.nvim_buf_get_name(buf))
    end
  end
  client.notify('event.open', { paths = open })
end

-- Treesitter: text of the function around the cursor.
local function enclosing_function()
  local ok, node = pcall(vim.treesitter.get_node)
  if not ok then
    return nil
  end
  while node do
    local t = node:type()
    if t:find('function') or t:find('method') or t == 'func_literal' then
      local text = vim.treesitter.get_node_text(node, 0)
      return #text > 6000 and text:sub(1, 6000) or text
    end
    node = node:parent()
  end
end

local function selection(opts)
  if not opts or opts.range == 0 then
    return nil
  end
  local buf = vim.api.nvim_get_current_buf()
  local lines = vim.api.nvim_buf_get_lines(buf, opts.line1 - 1, opts.line2, false)
  return {
    file = vim.api.nvim_buf_get_name(buf),
    start = opts.line1,
    ['end'] = opts.line2,
    text = table.concat(lines, '\n'),
  }
end

-- Actions ------------------------------------------------------------------

-- Asks and reviews from this Neovim session continue one conversation, so
-- the duck remembers what was said; :Duck new starts another.
local conversation = nil

local function remember(msg)
  if msg.result and msg.result.conversation and msg.result.conversation ~= 0 then
    conversation = msg.result.conversation
  end
end

function M.new_conversation()
  conversation = nil
  vim.notify('🦆 new conversation')
end

function M.ask(question, opts)
  local sel = selection(opts)
  local function go(q)
    if not q or vim.trim(q) == '' then
      return
    end
    ui.stream(client, 'ask', 'ask', { question = q, selection = sel, conversation = conversation }, remember)
  end
  if question and question ~= '' then
    go(question)
  else
    vim.ui.input({ prompt = '🦆 ask: ' }, go)
  end
end

function M.ask_about(id)
  ui.stream(client, 'ask about #' .. id, 'ask', { about = id, conversation = conversation }, remember)
end

function M.review()
  -- An empty Lua table encodes as a JSON array, so send no params at all
  -- until there is a conversation to continue.
  ui.stream(client, 'review', 'review', conversation and { conversation = conversation } or nil, remember)
end

local function show_patch(params)
  vim.notify('🦆 writing…')
  client.call('write', params, function(err, patch)
    if err then
      return vim.notify('🦆 ' .. err, vim.log.levels.ERROR)
    end
    ui.review_patch(client, client.root(), patch)
  end)
end

function M.write(target, opts)
  local sel = selection(opts)
  local function go(t)
    if not t or vim.trim(t) == '' then
      return
    end
    show_patch({ target = t, selection = sel })
  end
  if target and target ~= '' then
    go(target)
  else
    vim.ui.input({ prompt = '🦆 write (e.g. "step 2", "next", or a description): ' }, go)
  end
end

function M.fix(id)
  show_patch({ target = 'fix', about = id })
end

function M.inbox()
  local qf = {}
  for _, it in ipairs(inbox.items) do
    table.insert(qf, {
      filename = it.file ~= '' and it.file and (client.root() .. '/' .. it.file) or nil,
      lnum = it.line or 0,
      text = string.format('#%d [%s] %s — %s', it.id, it.severity, it.title, it.body or ''),
      type = it.severity == 'blocker' and 'W' or 'I',
    })
  end
  vim.fn.setqflist({}, ' ', { title = '🦆 inbox (' .. inbox.volume .. ')', items = qf })
  if #qf == 0 then
    vim.notify('🦆 inbox is empty (volume: ' .. inbox.volume .. ')')
  else
    vim.cmd('copen')
  end
end

-- act picks an inbox item and what to do with it.
function M.act()
  if #inbox.items == 0 then
    return vim.notify('🦆 inbox is empty')
  end
  vim.ui.select(inbox.items, {
    prompt = '🦆 inbox',
    format_item = function(it)
      return string.format('#%d [%s] %s', it.id, it.severity, it.title)
    end,
  }, function(it)
    if not it then
      return
    end
    local actions = { 'Ask about this', 'Ask for a fix', 'Dismiss', 'Dismiss: not useful…' }
    vim.ui.select(actions, { prompt = '#' .. it.id .. ' ' .. it.title }, function(choice)
      if choice == actions[1] then
        M.ask_about(it.id)
      elseif choice == actions[2] then
        M.fix(it.id)
      elseif choice == actions[3] then
        client.call('inbox.dismiss', { id = it.id }, function() end)
      elseif choice == actions[4] then
        vim.ui.input({ prompt = 'Why? ' }, function(reason)
          client.call('inbox.dismiss', { id = it.id, reason = reason or '' }, function() end)
        end)
      end
    end)
  end)
end

function M.holes()
  client.call('holes', nil, function(err, holes)
    if err then
      return vim.notify('🦆 ' .. err, vim.log.levels.ERROR)
    end
    local qf = {}
    for _, h in ipairs(holes or {}) do
      table.insert(qf, { filename = client.root() .. '/' .. h.file, lnum = h.line, text = h.text })
    end
    vim.fn.setqflist({}, ' ', { title = '🦆 holes', items = qf })
    if #qf == 0 then
      vim.notify('🦆 no holes left')
    else
      vim.cmd('copen')
    end
  end)
end

function M.volume(level)
  client.call('volume', { level = level }, function(err)
    vim.notify('🦆 ' .. (err or ('volume: ' .. level)))
  end)
end

local function ask_each(questions, i, answers, done)
  if i > #questions then
    return done(answers)
  end
  vim.ui.input({ prompt = string.format('🦆 %d/%d %s\n> ', i, #questions, questions[i]) }, function(a)
    if a == nil then
      return vim.notify('🦆 planning cancelled')
    end
    table.insert(answers, { q = questions[i], a = a })
    ask_each(questions, i + 1, answers, done)
  end)
end

function M.plan(goal)
  if not goal or goal == '' then
    client.call('plan.active', nil, function(err, res)
      if err then
        return vim.notify('🦆 ' .. err, vim.log.levels.ERROR)
      end
      if not res.path or res.path == '' then
        return vim.ui.input({ prompt = '🦆 plan goal: ' }, function(g)
          if g and g ~= '' then
            M.plan(g)
          end
        end)
      end
      ui.plan_pane(client, res.path, nil)
    end)
    return
  end
  vim.notify('🦆 thinking about what to ask…')
  client.call('plan.questions', { goal = goal }, function(err, res)
    if err then
      return vim.notify('🦆 ' .. err, vim.log.levels.ERROR)
    end
    ask_each(res.questions or {}, 1, {}, function(answers)
      vim.notify('🦆 drafting the plan…')
      client.call('plan.draft', { goal = goal, answers = answers }, function(err2, draft)
        if err2 then
          return vim.notify('🦆 ' .. err2, vim.log.levels.ERROR)
        end
        client.call('plan.active', nil, function(_, active)
          local old = active and active.path ~= '' and active.path or nil
          ui.plan_pane(client, draft.path, draft.plan, function()
            -- One active plan per repo: the old one is marked done once the
            -- user saves the new one.
            if old and vim.fn.filereadable(old) == 1 then
              local lines = vim.fn.readfile(old)
              for i, l in ipairs(lines) do
                if l:match('^status:') then
                  lines[i] = 'status: done'
                  break
                end
              end
              vim.fn.writefile(lines, old)
            end
          end)
          vim.notify(
            '🦆 draft ready; :w the plan to keep it'
              .. (old and ' (the current active plan will be marked done)' or '')
          )
        end)
      end)
    end)
  end)
end

function M.plans()
  client.call('plan.list', nil, function(err, list)
    if err or not list or #list == 0 then
      return vim.notify('🦆 ' .. (err or 'no plans yet'))
    end
    vim.ui.select(list, {
      prompt = '🦆 plans',
      format_item = function(p)
        return string.format('%-7s %s', p.status, p.title)
      end,
    }, function(p)
      if p then
        ui.plan_pane(client, p.path, nil)
      end
    end)
  end)
end

-- tick marks step n done in the active plan, as a normal buffer edit.
function M.tick(n)
  n = tonumber(n)
  if not n or n < 1 or n % 1 ~= 0 then
    return vim.notify('🦆 usage: :Duck tick <N>', vim.log.levels.WARN)
  end
  client.call('plan.active', nil, function(err, res)
    if err or not res.path or res.path == '' then
      return vim.notify('🦆 ' .. (err or 'no active plan'), vim.log.levels.WARN)
    end
    local buf = vim.fn.bufadd(res.path)
    vim.fn.bufload(buf)
    for i, line in ipairs(vim.api.nvim_buf_get_lines(buf, 0, -1, false)) do
      local pre, post = line:match('^(%s*[-*]%s+%[)%s(%]%s+' .. n .. '%..*)$')
      if pre then
        vim.api.nvim_buf_set_lines(buf, i - 1, i, false, { pre .. 'x' .. post })
        vim.api.nvim_buf_call(buf, function()
          vim.cmd('silent write')
        end)
        return vim.notify('🦆 ticked step ' .. n)
      end
    end
    vim.notify('🦆 no open step ' .. n, vim.log.levels.WARN)
  end)
end

-- statusline component, e.g. for lualine: { require('duck').status }
function M.status()
  if not client.connected() then
    return ''
  end
  local n = #inbox.items
  return n > 0 and ('🦆 ' .. n) or '🦆'
end

-- :Duck ------------------------------------------------------------------

local subcommands = {
  ask = function(args, opts)
    M.ask(args, opts)
  end,
  write = function(args, opts)
    M.write(args, opts)
  end,
  review = M.review,
  new = M.new_conversation,
  inbox = M.inbox,
  act = M.act,
  plan = function(args)
    M.plan(args)
  end,
  plans = M.plans,
  tick = function(args)
    M.tick(args)
  end,
  holes = M.holes,
  quiet = function()
    M.volume('quiet')
  end,
  normal = function()
    M.volume('normal')
  end,
  chatty = function()
    M.volume('chatty')
  end,
  status = function()
    client.call('status', nil, function(err, s)
      vim.notify(
        err and ('🦆 ' .. err)
          or string.format(
            '🦆 %s · provider %s · volume %s · inbox %d · plan %s',
            s.root,
            s.provider,
            s.volume,
            s.inbox,
            s.plan ~= '' and s.plan or 'none'
          )
      )
    end)
  end,
}

function M.command(opts)
  local sub, rest = opts.args:match('^(%S+)%s*(.*)$')
  local f = subcommands[sub or 'inbox']
  if not f then
    return vim.notify('🦆 unknown subcommand: ' .. (sub or ''), vim.log.levels.ERROR)
  end
  f(rest, opts)
end

function M.complete(arglead, cmdline)
  if cmdline:match('^%S+%s+%S+%s') then
    return {}
  end
  return vim.tbl_filter(function(s)
    return s:find(arglead, 1, true) == 1
  end, vim.tbl_keys(subcommands))
end

function M.setup(opts)
  config = vim.tbl_deep_extend('force', config, opts or {})
  client.cmd = config.cmd
  if did_setup then
    return
  end
  did_setup = true
  client.on_connect = subscribe

  -- Also defined here because plugin managers that add nvim/ to the
  -- runtimepath late never source plugin/duck.lua.
  vim.api.nvim_create_user_command('Duck', M.command, {
    nargs = '*',
    range = true,
    desc = 'duck pair programmer',
    complete = M.complete,
  })

  local group = vim.api.nvim_create_augroup('duck', { clear = true })
  local function path(ev)
    return vim.api.nvim_buf_get_name(ev.buf)
  end
  vim.api.nvim_create_autocmd('BufWritePost', {
    group = group,
    callback = function(ev)
      refresh_holes(ev.buf)
      if vim.bo[ev.buf].buftype == '' then
        client.notify('event.save', { path = path(ev) })
      end
    end,
  })
  vim.api.nvim_create_autocmd('BufReadPost', {
    group = group,
    callback = function(ev)
      refresh_holes(ev.buf)
      refresh_diagnostics()
    end,
  })
  vim.api.nvim_create_autocmd('CursorHold', {
    group = group,
    callback = function(ev)
      if vim.bo[ev.buf].buftype ~= '' then
        return
      end
      client.notify('event.cursor', {
        path = path(ev),
        line = vim.api.nvim_win_get_cursor(0)[1],
        ['function'] = enclosing_function(),
      })
    end,
  })
  vim.api.nvim_create_autocmd('DiagnosticChanged', {
    group = group,
    callback = function(ev)
      if not client.connected() or vim.bo[ev.buf].buftype ~= '' then
        return
      end
      local items = {}
      local names = { 'error', 'warning', 'info', 'hint' }
      for _, d in ipairs(vim.diagnostic.get(ev.buf)) do
        if d.namespace ~= ns and d.namespace ~= holes_ns then
          table.insert(items, {
            line = d.lnum + 1,
            severity = names[d.severity] or 'info',
            message = d.message,
            source = d.source,
          })
        end
      end
      client.notify('event.diagnostics', { path = path(ev), items = items })
    end,
  })
  vim.api.nvim_create_autocmd({ 'BufAdd', 'BufDelete' }, {
    group = group,
    callback = function()
      vim.schedule(function()
        local open = {}
        for _, buf in ipairs(vim.api.nvim_list_bufs()) do
          if vim.bo[buf].buflisted and vim.api.nvim_buf_get_name(buf) ~= '' then
            table.insert(open, vim.api.nvim_buf_get_name(buf))
          end
        end
        client.notify('event.open', { paths = open })
      end)
    end,
  })

  if config.keymaps then
    vim.keymap.set('n', '<leader>da', function()
      M.ask()
    end, { desc = 'duck: ask' })
    vim.keymap.set('x', '<leader>da', ':Duck ask<cr>', { desc = 'duck: ask about selection' })
    vim.keymap.set('n', '<leader>dw', function()
      M.write()
    end, { desc = 'duck: write' })
    vim.keymap.set('x', '<leader>dw', ':Duck write<cr>', { desc = 'duck: write for selection' })
  end

  -- Start (or reach) the daemon right away inside a repo, so events flow.
  if client.root() then
    client.connect(function(err)
      if err then
        vim.notify('🦆 ' .. err, vim.log.levels.WARN)
      end
    end)
  end
end

return M
