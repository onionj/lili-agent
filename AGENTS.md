# Repository Guidelines

## Project structure

Lili is a Go agent with web and Telegram interfaces. Start at `cmd/main.go` for CLI entry points and `internal/server/` for route and tool registration. The agent loop and session history live in `internal/agent/`, tool implementations in `internal/tools/`, and provider requests in `pkg/llm/`. Web handlers live in `internal/handlers/` and Telegram message handling in `internal/adapters/telegram/`.

Edit dashboard templates in `web/templates/` and styles in `web/static/`. Runtime prompts and bundled skills live under `prompts/`. SQLite schema changes belong in `migrations/`.

## Local development

Use Go 1.26+ and the `templ` version listed in `README.md`. For a fresh checkout, copy `.env.example` to `.env`, generate a JWT secret with `openssl rand -hex 32`, and set the admin password and model connection.

- `make run` starts the local server at `http://127.0.0.1:8085` by default.
- `make build` produces the CGO-disabled binary at `dist/lili-agent`.
- `CGO_ENABLED=0 make runtest` regenerates templates and runs the Go test suite.
- `make testcover` generates a coverage profile and opens the HTML report.

## Coding conventions

Format Go files with `gofmt`, which uses tabs for indentation. Edit `.templ` sources and run `make templates` to regenerate their `_templ.go` counterparts. Keep user-visible messages in `internal/locale/`. Use `T(ctx, locale.Key)` in templates and `locale.Text(language, locale.Key)` in adapters. Add each language’s translations in its own Go file and register its code, name, and direction in the shared catalog. Keep code, JSON, and tool details left-to-right in both languages.

Keep web turn execution independent of the HTTP request context so reloading a tab preserves ongoing work. Call the model directly for internal summaries and titles to keep helper prompts out of visible chat history.

## Testing and review

Use the installed ECC skills for implementation and verification. Apply `tdd-workflow` to behavior changes, `verification-loop` to reviews, and `e2e-testing` to browser scenarios. Use the repository's Go and Make commands for the checks.

Place Go tests alongside their packages in `*_test.go` files using `TestBehaviorName` functions. Use Go’s `testing` package and existing Testify assertions. Put cross-package scenarios in `test/integration/`. For installer changes, also run `go test -count=1 ./test/installer`.

Use a short, descriptive commit subject such as `Restore tool progress after chat refresh`. In pull requests, describe the user-visible behavior, list verification commands, link relevant issues, and include screenshots for visual changes.

Real-model evaluations are excluded from normal Go tests. To run one explicitly with synthetic inputs and the configured router, use `LILI_TEST_LIVE_ROUTER=1 go test -tags=liveeval -count=1 ./internal/agent -run '^TestLiveReviewRecognizesMilestone$'`. These evaluations can incur provider charges.

## Messaging adapters

Put push-channel adapters under `internal/adapters/` and register their factories with `server.New`. Follow the [messaging adapter guide](internal/adapters/README.md) for the ingress contract, presentation methods, and tests.
