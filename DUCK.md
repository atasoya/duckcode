# DUCK.md

## Stack
- Go 1.26, module `github.com/atasoya/duckcode`; single binary `cmd/duck`, macOS/Linux only.
- Neovim plugin in `nvim/` (Lua, lazy.nvim style, stylua-formatted — `nvim/stylua.toml`).
- Key deps: `anthropic-sdk-go` (Anthropic Messages API), `BurntSushi/toml` (config), `creack/pty` + `golang.org/x/term` (watch mode), `fsnotify` (file watching).

## Layout
- `cmd/duck/` — CLI only: `main.go` (flags, help, TTY/paint helpers), `commands.go`, `plan.go`, `write.go`. Business logic lives in `internal/`.
- `internal/` — one package per concern: `daemon` (long-lived per-repo server), `rpc` (socket protocol + client), `llm` (provider config/client), `context` (git + `.duck` state store), `plan`, `patch`, `trigger` (cheap event rules), `watch` (files + pty runner).
- `prompts/` — all LLM prompts as markdown files, loaded via `prompts.Get`; keep prompt text out of Go code.
- Runtime data goes in `.duck/` (socket, `daemon.log`, `state/`, `plans/`), gitignored via `.duck/.gitignore` — never the repo root or user config.
- User config is `~/.config/duck/config.toml`; it stores env-var *names* for keys, never secrets.

## Conventions (naming, errors, logging, tests, logs, comments)
- Idiomatic Go: exported symbols concise (`Root`, `Dial`, `Apply`), unexported helpers lowercase; methods on the owning type (`func (d *Daemon) ...`).
- Tests are standard `_test.go` next to the package (`envelope_test.go`, `patch_test.go`, …); table-style plain tests, no external test framework visible.
- Errors: return `error` up the stack; no panics for expected conditions. Severity is a shared concept (`rpc.Severity`: HINT/INFO/WARN → consider/should-fix/blocker).
- Logging goes to `.duck/daemon.log` from the daemon, not stdout noise; CLI output uses the paint helpers (`red`, `green`, `dim`, …) in `cmd/duck/main.go`.
- Product invariants are load-bearing: daemon never writes source files; patches carry a base-file hash and are refused if the file changed; secrets are redacted (`context.Redact`, `FindSecret`, `IsSensitive`) before anything leaves the process.
- Safety rules apply to us too: respect `.gitignore`, never send `.env`/key/cert files, duck suggests commands but never runs them.

## Commands (build, test, lint, as found in the repo)
- `go install github.com/atasoya/duckcode/cmd/duck@latest` — install.
- `go build ./...`, `go test ./...` — build and test (standard Go tooling; no Makefile/CI config visible in the map).
- Releases via `.goreleaser.yaml`; Lua formatting via stylua with `nvim/stylua.toml`.

## Things to avoid
- Don't put secrets, keys, or API tokens in config, prompts, or the repo — config references env vars by name only.
- Don't write to source files from the daemon or any background path; all changes go through an approved patch with a hash check.
- Don't bypass the cheap-rules-first pipeline (cooldowns, dismissals, triage model) with direct LLM calls from new code paths.
- Don't add pop-ups/notifications for routine events — comments go to the inbox; only user-saved secrets interrupt.
- Don't put prompt text in Go constants; add a markdown file under `prompts/` and fetch it with `prompts.Get`.
