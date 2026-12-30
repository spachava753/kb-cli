# AGENTS.md

`kb` is a Go CLI for keeping an LLM-first Markdown wiki in Git. Read [README.md](README.md) for what it does and [docs/architecture.md](docs/architecture.md) for how.

## Layout

- `cmd/kb`: CLI entry point, help text (`main.go`), and the `kb guide` text (`guide.go`).
- `internal/config`: user config and `.kb.json` loading and validation.
- `internal/check`: content checks, backlinks, areas, and commit validation. Read-only.
- `internal/repo`: the Git workflow (begin, finish, sync, watch, log, init).
- `internal/proc`: runs a command so that a timeout kills its whole process tree (Unix and Windows versions).
- `internal/scaffold`: starter files for `kb init`.
- `skills/kb/SKILL.md`: the agent skill. Keep it short; detailed rules belong in `kb guide`.

## Working on it

- Build, vet and test: `go build ./... && go vet ./... && go test -race ./...`. Tests create temporary Git repos and need `git` on `PATH`.
- `go.mod` targets Go 1.24; don't use newer standard library APIs.
- `kb` supports Linux, macOS and Windows. Put OS calls in `_unix.go`/`_windows.go` files, and check `GOOS=windows go vet ./...` when you touch processes, files or paths. Paths `kb` prints use forward slashes on every platform (`config.AbsPath`). Tests that need a shell go through a Git alias or hook, because `sh` may not be on `PATH` on Windows.
- Keep wiki-specific rules out of the code. Anything one wiki might want differently belongs in `.kb.json` (see `internal/config`), with a generic default.
- When you change a command, flag, check, or config field, update the help text in `cmd/kb/main.go`, `kb guide` in `cmd/kb/guide.go`, and the docs in `docs/` together.
- Test fixtures use made-up content. Don't put real names, paths, or personal details in tests or examples.
