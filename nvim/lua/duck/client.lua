-- Connection to the duck daemon over .duck/duck.sock (JSON lines).
local M = {}

local uv = vim.uv or vim.loop

local state = {
  pipe = nil,
  connecting = false,
  waiting = {}, -- callbacks waiting for the connection
  handlers = {}, -- request id -> function(msg)
  next_id = 0,
  partial = '',
  root = nil,
}

M.cmd = 'duck'
M.on_connect = nil -- set by init.lua

function M.root()
  if state.root == nil then
    local out = vim.fn.systemlist({ 'git', '-C', vim.fn.getcwd(), 'rev-parse', '--show-toplevel' })
    state.root = (vim.v.shell_error == 0 and out[1]) or false
  end
  return state.root or nil
end

function M.connected()
  return state.pipe ~= nil
end

local function dispatch(line)
  local ok, msg = pcall(vim.json.decode, line, { luanil = { object = true, array = true } })
  if not ok or type(msg) ~= 'table' then
    return
  end
  local h = state.handlers[msg.id]
  if msg.done then
    state.handlers[msg.id] = nil
  end
  if h then
    vim.schedule(function()
      h(msg)
    end)
  end
end

local function on_read(err, data)
  if err or not data then
    -- Daemon went away (idle exit or crash): fail pending requests.
    local pending = state.handlers
    state.handlers = {}
    if state.pipe then
      state.pipe:close()
      state.pipe = nil
    end
    for id, h in pairs(pending) do
      vim.schedule(function()
        h({ id = id, done = true, error = 'connection to duck daemon lost' })
      end)
    end
    return
  end
  state.partial = state.partial .. data
  while true do
    local nl = state.partial:find('\n', 1, true)
    if not nl then
      break
    end
    local line = state.partial:sub(1, nl - 1)
    state.partial = state.partial:sub(nl + 1)
    dispatch(line)
  end
end

local function flush_waiting(err)
  local waiting = state.waiting
  state.waiting = {}
  state.connecting = false
  for _, cb in ipairs(waiting) do
    vim.schedule(function()
      cb(err)
    end)
  end
end

local function try_connect(sock, attempts_left, started)
  local pipe = uv.new_pipe(false)
  pipe:connect(uv.fs_readlink(sock) or sock, function(err)
    if not err then
      state.pipe = pipe
      state.partial = ''
      pipe:read_start(on_read)
      flush_waiting(nil)
      if M.on_connect then
        vim.schedule(M.on_connect)
      end
      return
    end
    pipe:close()
    if not started then
      vim.schedule(function()
        if vim.fn.executable(M.cmd) ~= 1 then
          flush_waiting(M.cmd .. ' is not on PATH')
          return
        end
        vim.system({ M.cmd, 'daemon' }, { cwd = M.root(), detach = true })
        try_connect(sock, 50, true)
      end)
    elseif attempts_left > 0 then
      vim.defer_fn(function()
        try_connect(sock, attempts_left - 1, true)
      end, 100)
    else
      flush_waiting('duck daemon did not start; see .duck/daemon.log')
    end
  end)
end

-- connect calls cb(err) once connected, starting the daemon if needed.
function M.connect(cb)
  if state.pipe then
    return cb(nil)
  end
  local root = M.root()
  if not root then
    return cb('not inside a git repository')
  end
  table.insert(state.waiting, cb)
  if state.connecting then
    return
  end
  state.connecting = true
  -- Long repo paths get a short socket under /tmp that duck.sock links to.
  local sock = root .. '/.duck/duck.sock'
  try_connect(sock, 0, false)
end

local function send(obj)
  state.pipe:write(vim.json.encode(obj) .. '\n')
end

-- request sends method with params. on_msg gets every reply message
-- ({delta=...}, {event=..., result=...}, and finally {done=true, result|error}).
function M.request(method, params, on_msg)
  M.connect(function(err)
    if err then
      return on_msg({ done = true, error = err })
    end
    state.next_id = state.next_id + 1
    local id = state.next_id
    state.handlers[id] = on_msg
    send({ id = id, method = method, params = params or vim.empty_dict() })
  end)
end

-- call is request for methods that only matter once done: cb(err, result).
function M.call(method, params, cb)
  M.request(method, params, function(msg)
    if msg.done then
      cb(msg.error, msg.result)
    end
  end)
end

-- notify sends an event if connected. Events never start the daemon on their
-- own; the first command or the startup connect does.
function M.notify(method, params)
  if state.pipe then
    send({ id = 0, method = method, params = params })
  end
end

return M
