if vim.g.loaded_duck then
  return
end
vim.g.loaded_duck = true

vim.api.nvim_create_user_command('Duck', function(opts)
  require('duck').command(opts)
end, {
  nargs = '*',
  range = true,
  desc = 'duck pair programmer',
  complete = function(arglead, cmdline)
    return require('duck').complete(arglead, cmdline)
  end,
})

-- Without an explicit setup() call (e.g. lazy.nvim without opts), start with
-- defaults once startup is done. setup() is idempotent.
vim.api.nvim_create_autocmd('VimEnter', {
  once = true,
  callback = function()
    if vim.g.duck_auto_setup ~= false then
      require('duck').setup()
    end
  end,
})
