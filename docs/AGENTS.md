# Instructions for coding agents

Read [SCOPE.md](SCOPE.md) and [ARCHITECTURE.md](ARCHITECTURE.md) before changing anything. The human directs design and reviews at milestone boundaries; you implement.

## Working rules
- Work on **one milestone at a time** (see [ROADMAP.md](ROADMAP.md)). Do not start later milestones early.
- **Do not change the contracts** in ARCHITECTURE.md (entities in ENTITIES.md, commands in CLI.md, Provider interface, store interfaces, OpenAPI) without proposing it first and recording a decision in `docs/decisions/`.
- If a requirement is ambiguous or you must choose between designs, ask. Don't guess on contracts.
- Keep changes small and reviewable. Prefer a working vertical slice over broad scaffolding.
- Update the docs in the same change when behaviour or structure changes.

## Architecture rules
- The CLI is a thin client of the HTTP API. No business logic in `cmd/`.
- Provider-specific formatting and quirks live **only** in `internal/provider/<name>/`.
- Stored data is provider-neutral. Never persist a provider's wire format.
- Persist the user message before calling any model. Persist partial output on cancel.
- Everything external (providers, stores, vector DB, STT) is behind an interface with a fake for tests.
- Everything under `internal/`. No exported packages until the human says so.

## Go conventions
- Go modules, current stable Go. `gofmt` and `go vet` clean; use `golangci-lint` once configured.
- Pass `context.Context` first; honour cancellation in all streaming paths.
- Return errors with `%w` wrapping; no panics in library code.
- No CGO (use pure-Go SQLite) so cross-compiling to Windows, macOS and Linux stays trivial.
- Standard library first; add a dependency only when it clearly earns its place, and say why.

## Testing
- Unit tests for every package; table-driven where natural.
- Provider adapters get contract tests against recorded fixtures; live-model tests are tagged and opt-in.
- The context engine needs an **evaluation harness** (long conversations, fact retention after summarisation, token budget adherence) before it is considered done.
- A milestone is done only when its acceptance criteria in ROADMAP.md pass and tests are green.

## Security and privacy
- Secrets only in the OS keychain. Never log keys, prompts or user content at default log level.
- Server binds to localhost and requires the local token.
- No outbound network calls other than to configured providers.

## Definition of done (per change)
Builds, tests pass, lint clean, docs updated, no contract changes without a decision record.

## Environment notes
- Primary development platform is Windows 11 (PowerShell). Keep paths and process handling cross-platform. Per-OS code lives in files with build tags (`_windows.go`, `_darwin.go`, `_other.go`); run `GOOS=darwin go vet ./...` (and `linux`) before finishing a change.
