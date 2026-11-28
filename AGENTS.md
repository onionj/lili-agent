# Repository Guidelines

## Project structure

Lili is a Go agent with web and Telegram interfaces. Start at `cmd/main.go` for CLI entry points and `internal/server/` for route and tool registration. The agent loop and session history live in `internal/agent/`, tool implementations in `internal/tools/`, and provider requests in `pkg/llm/`. Web handlers live in `internal/handlers/` and Telegram message handling in `internal/telegram/`.

Edit dashboard templates in `web/templates/` and styles in `web/static/`. Runtime prompts and bundled skills live under `prompts/`. SQLite schema changes belong in `migrations/`.

## Local development

Use Go 1.26+ and the `templ` version listed in `README.md`. For a fresh checkout, copy `.env.example` to `.env`, generate a JWT secret with `openssl rand -hex 32`, and set the admin password and model connection.

- `make run` starts the local server at `http://127.0.0.1:8085` by default.
- `make build` produces the CGO-disabled binary at `dist/lili-agent`.
- `CGO_ENABLED=0 make runtest` regenerates templates and runs the Go test suite.
- `make testcover` generates a coverage profile and opens the HTML report.

## Coding conventions

Format Go files with `gofmt`, which uses tabs for indentation. Edit `.templ` sources and run `make templates` to regenerate their `_templ.go` counterparts. Use `T(ctx, en, fa)` for panel labels. Keep code, JSON, and tool details left-to-right in both languages.

Keep web turn execution independent of the HTTP request context so reloading a tab preserves ongoing work. Call the model directly for internal summaries and titles to keep helper prompts out of visible chat history.

## Testing and review

Place Go tests alongside their packages in `*_test.go` files using `TestBehaviorName` functions. Use Go’s `testing` package and existing Testify assertions. Put cross-package scenarios in `test/integration/`. For installer changes, also run `python3 test/installer/test_install.py`.

Git history contains a single release commit. Use a short, descriptive subject such as `Restore tool progress after chat refresh`. In pull requests, describe the user-visible behavior, list verification commands, link relevant issues, and include screenshots for visual changes.
