# DUCK.md

## Stack
- Go 1.26 (module `github.com/atasoya/duckcode`), single binary `cmd/duck`; macOS/Linux only.
- Neovim plugin in `nvim/` (Lua, lazy.nvim style, formatted with stylua via `nvim/stylua.toml`).
- Deps: `anthropic-sdk-go` (Anthropic Messages API), `BurntSushi/toml`, `creack/pty` + `golang.org/x/term` (watch mode), `fsnotify`.

## Layout
- `cmd/duck/` — CLI only. `main.go` holds the subcommand switch, usage text and paint helpers; one `cmdX(args []string) error` per command, split across `commands.go` / `plan.go` / `write.go`. No business logic here.
- `internal/` — one package per concern: `daemon` (per-repo server), `rpc` (socket protocol + client), `llm` (config + client), `context` (git + `.duck` state), `plan`, `patch`, `trigger` (cheap event rules), `watch` (files + pty).
- `prompts/` — every LLM prompt is a markdown file fetched with `prompts.Get`; prompt text never lives in Go (the `banner` const in `main.go` is explicitly not a prompt).
- `nvim/lua/duck/` — `init.lua` commands, `client.lua` socket RPC, `ui.lua` floating windows; `nvim/plugin/duck.lua` registers the `:Duck` commands.
- Runtime data goes in `.duck/` (socket, `daemon.log`, `state/`, `plans/`), gitignored by `.duck/.gitignore`. User config is `~/.config/duck/config.toml`.

## Conventions (naming, errors, logging, tests, comments)
- Idiomatic Go: exported names short (`Root`, `Dial`, `Apply`), unexported lowercase; methods on the owning type (`func (d *Daemon) ...`). Generic helpers like `decode[T]` are package-level.
- Imports: stdlib block first, then the module; `internal/context` is aliased `duckctx` where the stdlib `context` is also imported (inferred: that alias is the convention).
- CLI: one `flag.NewFlagSet(name, flag.ExitOnError)` per command; bad invocation returns `errors.New("usage: ...")` — the error message *is* the usage line.
- Errors return `error` up the stack; no panics for expected conditions. Shared severity type `rpc.Severity`: HINT/INFO/WARN → consider / should fix / blocker.
- Daemon work is serialized through `d.do(...)` / `d.query(...)` wrappers on the store (inferred from `handlers.go`; follow it rather than touching `d.store` directly).
- Logging goes to `.duck/daemon.log` from the daemon, not stdout; CLI output uses the paint helpers (`red`, `green`, `dim`, …) in `cmd/duck/main.go`.
- Tests are plain `_test.go` files next to their package (`envelope_test.go`, `patch_test.go`); table-style, stdlib testing only — no third-party framework visible.
- Comments explain *why* (see the `banner` comment), not what.

## Commands (build, test, lint, as found in the repo)
- `go build ./...`, `go test ./...` — no Makefile or CI config visible in the map.
- `go install github.com/atasoya/duckcode/cmd/duck@latest` — install.
- Lua: stylua with `nvim/stylua.toml`. Releases: `.goreleaser.yaml`.

## Things to avoid
- No secrets in config, prompts or the repo — config stores env-var *names* (`api_key_env`), never keys.
- Never write source files from the daemon or any background path; changes only via an approved patch that carries the base-file hash.
- Never send `.env`/key/cert/credential files or unredacted output — `context.Redact`, `FindSecret`, `IsSensitive` run before anything leaves the process (`.gitignore` respected too).
- Don't short-circuit the cheap-rules-first pipeline (cooldowns → dismissals → triage model → comment) with direct LLM calls from new paths.
- No pop-ups for routine events: comments land in the inbox as diagnostics; only user-saved secrets interrupt.
- duck suggests commands, never runs them; it never ticks a plan step itself. The only runner is the user's own `!cmd` in the TUI Ask tab, which runs in the repo root and feeds its output to the duck like a watched command.
