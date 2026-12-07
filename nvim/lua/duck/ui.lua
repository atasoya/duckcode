-- Windows and buffers: the streamed answer float, the patch review view and
-- the plan chat pane.
local M = {}

local function scratch(name, ft)
  local buf = vim.api.nvim_create_buf(false, true)
  vim.bo[buf].bufhidden = 'wipe'
  vim.bo[buf].filetype = ft or 'markdown'
  if name then
    pcall(vim.api.nvim_buf_set_name, buf, name)
  end
  return buf
end

-- float opens a centered window and returns an appender for streamed text.
function M.float(title)
  local buf = scratch(nil, 'markdown')
  local width = math.min(100, math.floor(vim.o.columns * 0.8))
  local height = math.floor(vim.o.lines * 0.6)
  local win = vim.api.nvim_open_win(buf, true, {
    relative = 'editor',
    width = width,
    height = height,
    row = math.floor((vim.o.lines - height) / 2) - 1,
    col = math.floor((vim.o.columns - width) / 2),
    style = 'minimal',
    border = 'rounded',
    title = ' 🦆 ' .. title .. ' ',
    title_pos = 'center',
  })
  vim.wo[win].wrap = true
  vim.wo[win].linebreak = true
  vim.keymap.set('n', 'q', '<cmd>close<cr>', { buffer = buf, nowait = true })
  vim.keymap.set('n', '<esc>', '<cmd>close<cr>', { buffer = buf, nowait = true })
  local text = ''
  local function render()
    if vim.api.nvim_buf_is_valid(buf) then
      vim.api.nvim_buf_set_lines(buf, 0, -1, false, vim.split(text, '\n'))
      if vim.api.nvim_win_is_valid(win) then
        vim.api.nvim_win_set_cursor(win, { vim.api.nvim_buf_line_count(buf), 0 })
      end
    end
  end
  render()
  return {
    append = function(s)
      text = text .. s
      render()
    end,
    set = function(s)
      text = s
      render()
    end,
    buf = buf,
  }
end

-- stream sends a request and shows deltas in a float.
function M.stream(client, title, method, params, on_done)
  local f = M.float(title)
  f.set('…')
  local started = false
  client.request(method, params, function(msg)
    if msg.delta then
      if not started then
        f.set('')
        started = true
      end
      f.append(msg.delta)
    end
    if msg.done then
      if msg.error then
        f.set('Error: ' .. msg.error)
      elseif not started then
        f.set('(no answer)')
      end
      if on_done then
        on_done(msg)
      end
    end
  end)
end

-- Patches ------------------------------------------------------------------

local function buffer_text(buf)
  local lines = vim.api.nvim_buf_get_lines(buf, 0, -1, false)
  local text = table.concat(lines, '\n')
  if vim.bo[buf].eol and not (#lines == 1 and lines[1] == '') then
    text = text .. '\n'
  end
  return text
end

local function lines_match(buf, start, old)
  local cur = vim.api.nvim_buf_get_lines(buf, start - 1, start - 1 + #old, false)
  if #cur ~= #old then
    return false
  end
  for i, l in ipairs(old) do
    if cur[i] ~= l then
      return false
    end
  end
  return true
end

-- repo_path joins root and a patch-relative path, refusing to escape root.
-- Patch paths come over RPC, so they are checked again here.
local function repo_path(root, rel)
  local path = vim.fs.normalize(root .. '/' .. rel)
  if path ~= root and not path:find('^' .. vim.pesc(root) .. '/') then
    return nil
  end
  return path
end

-- apply_file applies accepted hunks with buffer edits, so u undoes them.
-- It refuses when the buffer no longer matches the patch's base hash.
local function apply_file(root, fp, accepted)
  local path = repo_path(root, fp.path)
  if not path then
    return nil, fp.path .. ': outside the repo'
  end
  local exists = (vim.uv or vim.loop).fs_stat(path) ~= nil
  local buf = vim.fn.bufadd(path)
  vim.fn.bufload(buf)
  vim.bo[buf].buflisted = true
  local loaded_empty = vim.api.nvim_buf_line_count(buf) == 1 and vim.api.nvim_buf_get_lines(buf, 0, 1, false)[1] == ''
  if fp.base_hash == '' then
    if exists or not loaded_empty then
      return nil, fp.path .. ': file already exists; ask for a new patch'
    end
  elseif vim.fn.sha256(buffer_text(buf)) ~= fp.base_hash then
    return nil, fp.path .. ': changed since the patch was proposed; ask for a new one'
  end
  local idx = {}
  for i, h in ipairs(fp.hunks) do
    if accepted[i] then
      table.insert(idx, i)
    end
  end
  -- A new file (or an empty buffer) is built by concatenating its hunks in
  -- order; set_lines per hunk would let each one wipe the last.
  local whole = fp.base_hash == '' or loaded_empty
  -- Otherwise go bottom-up so earlier hunks' line numbers stay valid; edits
  -- sharing a start are applied last-edited-first so they land in model order.
  table.sort(idx, function(a, b)
    if whole then
      return a < b
    end
    if fp.hunks[a].start ~= fp.hunks[b].start then
      return fp.hunks[a].start > fp.hunks[b].start
    end
    return a > b
  end)
  for _, i in ipairs(idx) do
    local h = fp.hunks[i]
    if not lines_match(buf, h.start, h.old_lines or {}) then
      return nil, fp.path .. ': changed since the patch was proposed; ask for a new one'
    end
  end
  local first = true
  for _, i in ipairs(idx) do
    local h = fp.hunks[i]
    vim.api.nvim_buf_call(buf, function()
      if not first then
        pcall(vim.cmd, 'undojoin')
      end
      if whole then
        local lines = vim.api.nvim_buf_get_lines(buf, 0, -1, false)
        if #lines == 1 and lines[1] == '' then
          lines = {}
        end
        vim.list_extend(lines, h.new_lines or {})
        vim.api.nvim_buf_set_lines(buf, 0, -1, false, lines)
      else
        vim.api.nvim_buf_set_lines(buf, h.start - 1, h.start - 1 + #(h.old_lines or {}), false, h.new_lines or {})
      end
    end)
    first = false
  end
  return buf, nil
end

-- review_patch shows a patch hunk by hunk. Keys: a accept, r reject (with a
-- reason), A accept all remaining, e edit the hunk, q finish. Accepted hunks
-- are applied when every hunk is decided or on q.
function M.review_patch(client, root, patch)
  local hunks = {}
  for fi, fp in ipairs(patch.files) do
    for hi, h in ipairs(fp.hunks) do
      table.insert(hunks, { fi = fi, hi = hi, path = fp.path, hunk = h, state = nil })
    end
  end
  local buf = scratch('duck://patch/' .. patch.id, 'diff')
  vim.cmd('botright split')
  local win = vim.api.nvim_get_current_win()
  vim.api.nvim_win_set_buf(win, buf)
  local starts = {}
  local reasons = {}
  local finished = false

  local function render()
    local lines =
      { '🦆 ' .. (patch.reason or ''), '   a accept · r reject · A accept all · e edit · q finish', '' }
    starts = {}
    for i, h in ipairs(hunks) do
      local mark = h.state == 'accept' and '[✓]' or h.state == 'reject' and '[✗]' or '[ ]'
      starts[i] = #lines + 1
      table.insert(lines, string.format('@@ %s %s:%d @@', mark, h.path, h.hunk.start))
      for _, l in ipairs(h.hunk.old_lines or {}) do
        table.insert(lines, '-' .. l)
      end
      for _, l in ipairs(h.hunk.new_lines or {}) do
        table.insert(lines, '+' .. l)
      end
      table.insert(lines, '')
    end
    vim.bo[buf].modifiable = true
    vim.api.nvim_buf_set_lines(buf, 0, -1, false, lines)
    vim.bo[buf].modifiable = false
  end

  local function current()
    local row = vim.api.nvim_win_get_cursor(0)[1]
    local found = 1
    for i, s in ipairs(starts) do
      if row >= s then
        found = i
      end
    end
    return found
  end

  local function finish()
    if finished then
      return
    end
    finished = true
    local per_file = {}
    local any = false
    for _, h in ipairs(hunks) do
      per_file[h.fi] = per_file[h.fi] or {}
      per_file[h.fi][h.hi] = h.state == 'accept'
      any = any or h.state == 'accept'
    end
    if #reasons > 0 then
      client.call('patch.reject', { id = patch.id, reason = table.concat(reasons, '; ') }, function() end)
    end
    if vim.api.nvim_buf_is_valid(buf) then
      pcall(vim.api.nvim_win_close, win, true)
    end
    if not any then
      vim.notify('🦆 nothing applied', vim.log.levels.INFO)
      return
    end
    local applied, errors, first_buf, expected = 0, {}, nil, {}
    for fi, fp in ipairs(patch.files) do
      if vim.tbl_contains(vim.tbl_values(per_file[fi] or {}), true) then
        local b, err = apply_file(root, fp, per_file[fi])
        if err then
          table.insert(errors, err)
        else
          applied = applied + 1
          first_buf = first_buf or b
          table.insert(expected, { path = repo_path(root, fp.path), content = buffer_text(b) })
        end
      end
    end
    if #expected > 0 then
      -- So the save that follows isn't reviewed as the user's own edit.
      client.call('patch.applied', { id = patch.id, files = expected }, function() end)
    end
    if first_buf then
      vim.api.nvim_set_current_buf(first_buf)
    end
    if #errors > 0 then
      vim.notify('🦆 refused:\n' .. table.concat(errors, '\n'), vim.log.levels.WARN)
    end
    if applied > 0 then
      vim.notify(string.format('🦆 applied to %d file(s); review, then :w (u undoes)', applied), vim.log.levels.INFO)
    end
  end

  local function decide(i, state)
    hunks[i].state = state
    render()
    for _, h in ipairs(hunks) do
      if not h.state then
        local nxt = i < #hunks and i + 1 or 1
        pcall(vim.api.nvim_win_set_cursor, win, { starts[nxt] or 1, 0 })
        return
      end
    end
    finish()
  end

  local o = { buffer = buf, nowait = true }
  vim.keymap.set('n', 'a', function()
    decide(current(), 'accept')
  end, o)
  vim.keymap.set('n', 'r', function()
    local i = current()
    vim.ui.input({ prompt = 'Why reject? (optional) ' }, function(reason)
      if reason and reason ~= '' then
        table.insert(reasons, string.format('%s:%d: %s', hunks[i].path, hunks[i].hunk.start, reason))
      end
      decide(i, 'reject')
    end)
  end, o)
  vim.keymap.set('n', 'A', function()
    for _, h in ipairs(hunks) do
      h.state = h.state or 'accept'
    end
    render()
    finish()
  end, o)
  vim.keymap.set('n', 'e', function()
    local i = current()
    local h = hunks[i]
    local ebuf = vim.api.nvim_create_buf(false, true)
    vim.bo[ebuf].buftype = 'acwrite'
    vim.bo[ebuf].bufhidden = 'wipe'
    pcall(vim.api.nvim_buf_set_name, ebuf, 'duck://hunk/' .. patch.id .. '/' .. i)
    vim.api.nvim_buf_set_lines(ebuf, 0, -1, false, h.hunk.new_lines or {})
    vim.bo[ebuf].filetype = vim.filetype.match({ filename = h.path }) or ''
    vim.bo[ebuf].modified = false
    vim.cmd('tab split')
    vim.api.nvim_win_set_buf(0, ebuf)
    vim.notify('🦆 edit the hunk, then :w to keep it (:q! to cancel)')
    vim.api.nvim_create_autocmd('BufWriteCmd', {
      buffer = ebuf,
      callback = function()
        h.hunk.new_lines = vim.api.nvim_buf_get_lines(ebuf, 0, -1, false)
        vim.bo[ebuf].modified = false
        vim.cmd('tabclose')
        if vim.api.nvim_win_is_valid(win) then
          vim.api.nvim_set_current_win(win)
        end
        decide(i, 'accept')
      end,
    })
  end, o)
  vim.keymap.set('n', 'q', finish, o)
  render()
  pcall(vim.api.nvim_win_set_cursor, win, { starts[1] or 1, 0 })
end

-- Plans --------------------------------------------------------------------

-- plan_pane opens the plan file in a split with a chat pane under it. Typing
-- in the chat pane and pressing <CR> in normal mode pushes back on the plan.
function M.plan_pane(client, path, text, on_saved)
  vim.cmd('vsplit ' .. vim.fn.fnameescape(path))
  local pbuf = vim.api.nvim_get_current_buf()
  local pwin = vim.api.nvim_get_current_win()
  if text then
    vim.api.nvim_buf_set_lines(pbuf, 0, -1, false, vim.split(text:gsub('\n$', ''), '\n'))
  end
  vim.bo[pbuf].filetype = 'markdown'
  if on_saved then
    vim.api.nvim_create_autocmd('BufWritePost', { buffer = pbuf, once = true, callback = on_saved })
  end

  local cbuf = scratch('duck://plan-chat', 'markdown')
  vim.cmd('belowright 10split')
  vim.api.nvim_win_set_buf(0, cbuf)
  local intro = {
    '🦆 Push back or ask for changes: type below, then <CR> in normal mode.',
    '   The plan file above is yours; edit it directly any time and :w to save.',
    '',
    '',
  }
  vim.api.nvim_buf_set_lines(cbuf, 0, -1, false, intro)
  local input_from = #intro

  local function send()
    local lines = vim.api.nvim_buf_get_lines(cbuf, input_from - 1, -1, false)
    local feedback = vim.trim(table.concat(lines, '\n'))
    if feedback == '' then
      return
    end
    vim.api.nvim_buf_set_lines(cbuf, -1, -1, false, { '', '🦆 …' })
    local plan_text = table.concat(vim.api.nvim_buf_get_lines(pbuf, 0, -1, false), '\n') .. '\n'
    client.call('plan.revise', { text = plan_text, feedback = feedback }, function(err, res)
      local out = err and ('Error: ' .. err) or res.reply
      local n = vim.api.nvim_buf_line_count(cbuf)
      vim.api.nvim_buf_set_lines(cbuf, n - 1, n, false, vim.split('🦆 ' .. out, '\n'))
      vim.api.nvim_buf_set_lines(cbuf, -1, -1, false, { '', '' })
      input_from = vim.api.nvim_buf_line_count(cbuf)
      if not err and res.plan ~= plan_text and vim.api.nvim_buf_is_valid(pbuf) then
        vim.api.nvim_buf_set_lines(pbuf, 0, -1, false, vim.split(res.plan:gsub('\n$', ''), '\n'))
      end
    end)
  end
  vim.keymap.set('n', '<CR>', send, { buffer = cbuf })
  vim.api.nvim_set_current_win(pwin)
end

return M
