# Architecture

Language: Go (module `crux`). One binary, `crux`, is both the CLI and the daemon. Pure-Go dependencies only (no CGO). Everything is under `internal/`.

## Shape
```
crux CLI ─────┐
Web UI ───────┼──► HTTP API (REST + SSE, localhost, bearer token) ──► Orchestrator
other clients ┘                                                         │
        ┌───────────────┬───────────────┬──────────────┬───────────────┤
        ▼               ▼               ▼              ▼               ▼
  Thread engine   Context engine   Knowledge      Router          Summaries
  (attach)        (budget)         (retrieve,     (binding        (background)
        │               │           learn)          policy)
        └──────┬────────┴───────┬───────┘              │
               ▼                ▼                      ▼
        Embedding service   Store (SQLite)       Providers: ollama, anthropic, stub
        (Ollama / built-in)                      (keys in the OS keychain)
```
The CLI and the UI are thin clients: they never format context or talk to providers.

## Packages
| Package | Role |
|---|---|
| `cmd/crux` | cobra commands; `connect()` starts the daemon on demand |
| `internal/api` | HTTP handlers, SSE, bearer-token auth, Host check against DNS rebinding, serves the UI |
| `internal/web` | the embedded UI (HTML, CSS, JS; no build step) and its Node tests |
| `internal/orchestrator` | one turn: resolve agent, wait for its turn, attach, persist, build context, route, stream (running tool calls, including `delegate`), persist; starts background work |
| `internal/scheduler` | Runs: creates and records them, one at a time per agent with a FIFO queue, approval of delegated Runs, cancellation, live change feed |
| `internal/run` | the Run entity |
| `internal/agent` | Agent and Binding entities, mention parsing |
| `internal/registry` | Provider and Model entities |
| `internal/conversation` | Message, Thread and attach-decision types |
| `internal/fact` | Knowledge fact entity |
| `internal/thread` | thread engine: continue, start or join, by rules and embeddings |
| `internal/contextengine` | token budget, safety net, summaries, abbreviation |
| `internal/summarize` | rolling thread summaries (LLM with mechanical fallback) |
| `internal/knowledge` | retrieval, automatic learning, add, edit, delete |
| `internal/embedding` | the configured embedding model |
| `internal/router` | binding policy: retries, fallbacks, sticky failover and recovery, removal promotion |
| `internal/provider` | the Provider interface; adapters `ollama`, `anthropic`, `stub` |
| `internal/providers` | builds an adapter from a registry entry (fetches the key from the keychain) |
| `internal/secrets` | OS keychain (Windows Credential Manager, macOS Keychain) |
| `internal/store`, `store/sqlite` | persistence interface and its SQLite implementation (versioned migrations) |
| `internal/hardware` | RAM detection for model suggestions |
| `internal/config`, `daemon`, `client`, `bootstrap`, `ids` | paths and token, the daemon process, the HTTP client, `crux init`, identifiers |

## Contracts
Entities are in [ENTITIES.md](ENTITIES.md). The `Provider` interface (`internal/provider`): `Name`, `Capabilities`, `CountTokens`, `Stream` (a request can offer tools and a stream can return a tool call); optional capabilities are separate interfaces (`Checker`, `ModelChecker`, `Manager`, `Embedder`). Errors are classified with `ErrTransient`, `ErrAuth` and `ErrModelNotFound`; all provider quirks live in the adapters. The store is an interface; SQLite is the only implementation.

## One turn
1. The daemon parses mentions and resolves the target agent (explicit `agent` field, else a leading `@agent:`, else the default). An unknown agent is an error.
1b. The turn becomes a **Run** and waits until its agent is free (one Run at a time per agent; the caller is told how many are ahead).
2. The **thread engine** embeds the message and attaches it to a thread (no LLM). The decision is logged.
3. The user message is **persisted first**.
4. Relevant **knowledge** is retrieved with the same embedding.
5. The **context engine** builds the request for each candidate model within its token budget.
6. The **router** opens the stream under the agent's binding policy, waiting for the first token so a failure before any output can still retry or fall back. If no model can serve, the agent returns the "unable to serve" notice instead of calling any LLM.
7. Tokens stream to the client over SSE. If the model calls a tool, Crux runs it and calls the model again, up to four times. The only tool is `delegate`: it starts a child Run for another agent, waits for its reply and hands the reply back to the model (see decision 0004). The reply is persisted with the model that actually answered (`incomplete` if cut short).
8. In the background: the thread summary is refreshed if the thread has grown, and facts are extracted from the exchange.

Changing an agent's model only changes its binding; history is untouched and the next context is built for the new model.

## Storage
SQLite (pure-Go driver), one connection, WAL. Schema versions: v1 entities and messages, v2 threads, thread links, attach log and settings, v3 knowledge, v4 context snapshots, v5 runs, v6 delegation settings, message source and run ID. Migrations run on open and are transactional. Vectors are stored as float32 blobs and compared in memory.

## API
REST for management and SSE for streaming (`/v1/ask`, model installs and embedding setup). Localhost only; every endpoint except health needs the bearer token; requests with a non-loopback `Host` are refused. There is no CORS, and the UI is served from the same origin with a strict CSP. `GET /v1/messages/{id}/context` returns what a turn sent to the model (see decision 0003). Runs have `GET /v1/runs`, `GET /v1/runs/{id}`, `POST /v1/runs/{id}/cancel|approve|reject` and the `GET /v1/events` stream (see decision 0004). There is no OpenAPI file yet.

## Security and privacy
- API keys live only in the OS keychain; they are never returned by the API or logged.
- A remote fallback never receives messages unless `allow_remote` was set for it.
- Learned knowledge and thread decisions stay on this machine; extraction and summaries use the agent's own model, so with a remote model that content is sent to it.
- No telemetry.
