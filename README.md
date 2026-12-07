# DuckCode

A pair programmer that acts like a senior engineer sitting next to you. duck watches your work, answers questions, plans features with you and proposes code and nothing reaches your files until you approve it.

It is a Go CLI plus a Neovim plugin (for now). Both talk to one daemon per repo, so a test failure seen by `duck watch` in your terminal is known when you ask in Neovim.

## Install

```sh
go install github.com/atasoya/duckcode/cmd/duck@latest
```

macOS and Linux only (for now).

### Neovim (lazy.nvim)

```lua
{
  'atasoya/duckcode',
  config = function(plugin)
    vim.opt.rtp:append(plugin.dir .. '/nvim')
    require('duck').setup({
      -- cmd = 'duck',             -- path to the binary
      -- keymaps = true,           -- <leader>da ask, <leader>dw write
      -- notify_blockers = false,  -- secrets always pop up; blockers too if true
    })
  end,
}
```

Add the inbox count to lualine with `{ require('duck').status }`.

## Providers

duck works with any provider that speaks the Anthropic Messages API. Out of the box it knows Claude (API key or your Claude subscription via the CLI), DeepSeek and Xiaomi MiMo Token Plan. With no config file, it uses whichever of `ANTHROPIC_API_KEY`, `DEEPSEEK_API_KEY` or `MIMO_API_KEY` is set.

Config lives at `~/.config/duck/config.toml`, never in the repo. It stores the name of the environment variable that holds each key, not the key:

```toml
default = "deepseek"
mode = "balanced"   # learn | balanced | ship
voice = "peer"      # mentor | peer
volume = "normal"   # quiet | normal | chatty

[providers.claude]
# defaults: https://api.anthropic.com, ANTHROPIC_API_KEY,
# claude-haiku-5-5 (triage) / claude-sonnet-5-5 (review)

[providers.deepseek]
base_url = "https://api.deepseek.com/anthropic"
api_key_env = "DEEPSEEK_API_KEY"
triage_model = "deepseek-flash"
review_model = "deepseek-v4-pro"

[providers.mimo]
# Copy the base URL from your Token Plan page. Token Plan keys start with tp-;
# pay-as-you-go sk- keys do not work here.
base_url = "https://token-plan-cn.xiaomimimo.com/anthropic"
api_key_env = "MIMO_API_KEY"
triage_model = "..."
review_model = "..."
```

Run `duck doctor` after changing it: it sends a tiny request to each model and tells you whether the key, base URL or model name is wrong.

### Claude subscription (Pro / Max)

Set `via = "claude-code"` to run replies through the Claude Code CLI you already have installed and signed in. duck never reads your subscription login; the CLI handles it. Tools are turned off for these calls, so the model can only reply with text.

```toml
[providers.claude-code]
via = "claude-code"
triage_model = "haiku"   # or a full model name
review_model = "sonnet"
```

It is offered automatically when `claude` is on your PATH, with no config file needed. Calls go through your subscription's usage limits, not API billing, and are slower than the API.

## Commands

| Commands | What it does |
| --- | --- |
| `duck` / `duck tui` | Full-screen TUI for everything below: live inbox, ask and review in conversations, history, plans (create, push back, tick, owners, switch active), write with hunk-by-hunk review, holes, config and doctor, and the daemon (log, stop, restart, `DUCK.md`, remove). |
| `duck ask "<question>"` | Answers using recent diffs, errors, the cursor and the active plan. `--file F` adds a file, `--about N` asks about inbox item N. Each ask starts a conversation; `--continue` follows up on the latest one and `--conversation N` on any. |
| `duck history` | Lists past conversations: asks and reviews, write requests with what you accepted or rejected, and plan sessions. `duck history N` shows one, `duck history delete N` removes it. Kept per repo in `.duck/state/history/`. |
| `duck watch -- <cmd>` | Runs your command in a pty and comments only when something matters. |
| `duck review` | Senior style review of the uncommitted diff, checked against the plan. |
| `duck plan "<goal>"` | Asks 2–4 questions, drafts a plan, takes push-back, saves it to `.duck/plans/`. `--file F` adds a file. |
| `duck write "<target>"` | Proposes a patch or a scaffold with holes for `step 2`, `next`, a description, or `--about N`. `--file F` adds a file. You accept, reject (with a reason) or edit each hunk. |
| `duck init` | Writes `DUCK.md` with the repo's conventions, after you confirm. |
| `duck doctor` | Checks every configured provider. |

Also: `duck plan` (show), `duck plan list`, `duck plan tick N`, `duck plan owner N you|pair|duck`, `duck plan revise "<feedback>"`, `duck inbox [dismiss N [reason]]`, `duck holes`, `duck volume quiet|normal|chatty`, `duck status`.

In Neovim: `:Duck ask`, `:Duck write`, `:Duck review`, `:Duck new` (start a new conversation; asks and reviews otherwise continue one), `:Duck inbox` (quickfix), `:Duck act` (pick an item: ask about it, ask for a fix, dismiss), `:Duck plan [goal]`, `:Duck plans`, `:Duck tick N`, `:Duck holes`, `:Duck quiet|normal|chatty`, `:Duck status`. Visual selections are sent with `:'<,'>Duck ask` and `:'<,'>Duck write`.

In the patch view: `a` accept hunk, `r` reject (asks why), `A` accept all, `e` edit the hunk, `q` finish. Patches are applied as normal buffer edits, so `u` undoes them, and you save with `:w`.

## How it behaves

- **Quiet by default.** Watching comments go to the inbox, never pop-ups, except a secret you just saved. They show as diagnostics (HINT / INFO / WARN for consider / should fix / blocker), so `]d` reaches them. `quiet` shows blockers only, `normal` adds should-fix, `chatty` shows everything.
- **Cheap rules first.** A failing command, the same error three times, errors that pile up in a watch-mode runner, a saved edit, a filled hole. Each goes through cooldowns and your dismissals, then a triage model, and only then does the stronger model write a comment. Dismiss with a reason and duck stops repeating itself.
- **You approve every change.** The daemon never writes source files. Every patch records the hash of the file it was based on. If the file changed since, the client refuses to apply it. Unprompted comments never include a patch, ask for a fix if you want one. duck never runs commands it suggests them.
- **Scaffolds with holes.** In `learn` mode, or for plan steps you own, duck writes the wiring and leaves the core logic to you, marked `🦆 YOUR TURN`. Holes are diagnostics in Neovim; when you fill one and save, duck reviews that piece.
- **Plans are yours.** Plain markdown in `.duck/plans/`, one active plan per repo. duck refers to plan steps in its comments, asks once when you edit a file outside the plan, and suggests ticking a step when its tests pass or you commit. It never ticks one itself.
- **Conventions win.** `DUCK.md` is part of every prompt; edit it to steer the duck.

## What gets sent to the provider

Only what the request needs: your question, the uncommitted diff (`git diff HEAD`), diffs of recent saves, the watched command's output, editor diagnostics, the function around your cursor, files you name, the active plan, `DUCK.md` and, for planning and `duck init`, a map of the file tree with top-level symbols. (possible to optimize)

duck respects `.gitignore`, never sends `.env` style files, keys, certificates or credential files, and redacts strings that look like secrets (API keys, tokens, private keys) from everything it sends.

## Files

- `.duck/duck.sock` — the daemon socket (a link to `/tmp/duck-<uid>/…` when the repo path is too long for a socket). The daemon starts on first use and exits after 15 idle minutes.
- `.duck/daemon.log`, `.duck/state/` log and inbox which is gitignored by `.duck/.gitignore`.
- `.duck/plans/*.md` — your plans commit them if you like.

## License

MIT
