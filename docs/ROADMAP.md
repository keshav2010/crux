# Roadmap

Milestones are sequential. Each had acceptance criteria that had to pass before the next started.

**Status: M0 to M5 are built and tested, so v1 as scoped in [SCOPE.md](SCOPE.md) is feature complete.** What has *not* been verified is anything that needs a real model or a real server; see "Verified and not verified" below.

| # | Milestone | Delivered | Acceptance, and how it is checked |
|---|---|---|---|
| M0 | Foundations | Entities, SQLite store, daemon with REST and SSE, stub provider, `crux init`, `crux ask`, `crux agent`, `crux daemon` | A message reaches the default agent, streams, and persists. Unit tests plus a manual run of the built binary |
| M1 | Ollama | Ollama adapter, `crux providers`, `crux models` (add, list, show, test, remove with impact preview, suggest), health checks, RAM-based model suggestions, `crux agent edit --model` | Provider and model lifecycle works end to end against a **fake Ollama server** (tests); the real server is not installed on the development machine |
| M2 | Claude and agents | Anthropic adapter, API keys in the OS keychain, `crux agent create/edit/delete`, `@agent:` routing, the router with all binding policies (retry, retry_then_alternative, failover_until_recovered, fail, promote_fallback), the "unable to serve" notice | Switching an agent from a local model to Claude keeps its history; fallback, sticky failover with recovery, remote opt-in and removal promotion behave as specified (router and API tests against fakes; keychain exercised for real on Windows; a fake key was correctly rejected by the real Anthropic API) |
| M3 | Context and threads | Thread engine (continue, start, join; rules and embeddings, no LLM), attach log and `crux debug attach`, context engine with token budget, safety net and linked summaries, rolling thread summaries, prompt caching for Claude, `crux embeddings setup`, `crux doctor`, evaluation harness | A 60-message conversation on a 1200-token model never exceeds its budget and keeps a fact from message 1, both with a scripted summariser and when the summary model fails (eval tests) |
| M4 | Knowledge | Fact entity, automatic extraction after each turn, retrieval into context, per-agent scope, `crux memory list/show/add/edit/delete` | A fact stated in one turn reaches the model later, is not visible to another agent, and can be edited and deleted (orchestrator test with a scripted model) |
| M5 | Web UI | `crux ui`, embedded UI (chat with streaming, `@agent:` routing and autocomplete, agent and model status, memory view), read-only history endpoint, explicit `agent` field on ask | 15 checks driven through a real headless browser: sign-in, streaming, mention routing, error display, status, memory add and delete, no console or CSP errors |

**Added after M5:** the web UI (Setup and Agents tabs) can create, edit and delete agents (persona, model, fallbacks with remote opt-in, outage and removal policies), add and remove providers (API keys go to the keychain), add models with live download progress, test and remove models (with the impact preview and optional purge) set up embeddings, and browse Ollama models (a built-in catalog with a RAM fit label, plus what the Ollama server already has) to install, register or use for embeddings. The browse feature adds `GET /v1/catalog` and `GET /v1/providers/{name}/installed` (see [decision 0002](decisions/0002-model-browse-endpoints.md)); no existing contract changed. `scripts/ui-smoke.mjs` covers agent and provider setup in a headless browser with a fake Ollama (`scripts/fake-ollama.mjs`) for model install and embeddings (30 checks pass). A real Ollama has not been tried.

**Context inspector and redesign:** each message in the web UI has a small "i". It opens a panel with the exact system prompt and messages that turn sent to the model, token statistics (window, budget, reserve, what the window was spent on), what was included (facts, summaries, thread messages, safety net, abbreviations) and how the thread engine placed the message. The context is saved per turn (see [decision 0003](decisions/0003-context-snapshots.md)). The UI has a light and a dark theme (follows the system, switchable, remembered).

**Made for newcomers to AI:** the UI is organised as Chat, Setup, Agents, Memory and Help. Setup is a three-step guide (connect Ollama or Claude, get a model with a plain-language "runs on your computer?" check, give it to an agent), and every term is explained where it appears and on the Help tab (a walkthrough of what happens when you send a message, and a glossary). Chat tells you when you are on the built-in test model, and offers things to try. It works on narrow screens. `scripts/ui-smoke.mjs` has 59 checks (with the fake Ollama).

**Agents working together:** an agent can hand a task to another agent. Every message is now a **Run** (one task for one agent, with a status), and an agent works on one Run at a time while the rest wait in line. Delegation is model-driven (the model calls a built-in `delegate` tool), opt-in per agent, limited to an allowlist, and any other target waits for your approval (a popup in the UI, or `crux runs approve`). The web UI has an Activity tab (who is working on what, and an arrow from each waiting agent to the agent doing its work), a task list with Stop and Cancel in each agent's chat, and delegated tasks labelled in the target's chat. The Provider interface gained tool calls (both adapters). See [decision 0004](decisions/0004-runs-and-delegation.md). Checked with fakes and a scripted model, 85 browser checks, and a throwaway daemon with the CLI; **not** with a real Ollama or Claude.

## Verified and not verified

Verified by automated tests: everything in the table above, against fakes and scripted models. Verified by hand on Windows: the CLI and daemon lifecycle, the keychain, the UI in headless Edge.

**Not verified, because it needs something this environment lacks:**
- Real Ollama: pulling models, chatting, embeddings (`nomic-embed-text`), and **tool calls** (which local models call `delegate` reliably). The adapter follows Ollama's documented API and is tested against a fake that mimics it.
- A real Claude request that succeeds (no API key was available), including `tool_use` for delegation. Request shape, headers, streaming, error classification and prompt-cache markers are tested against a fake of the Messages API.
- **Thread thresholds with real embeddings.** The defaults (continue 0.55, join 0.60) are starting points. The built-in lexical embedder is weak (it split one Go conversation into two threads), so these need tuning once `nomic-embed-text` is in use.
- Summary and fact-extraction **quality** with a real LLM. The harness proves the mechanics and the fallbacks, not how well a given model summarises.
- **macOS** (see [decision 0005](decisions/0005-macos.md)): it cross-compiles (`GOOS=darwin`, arm64 and amd64) and `go vet` is clean, but nothing was run on a Mac. Untried there: the `security`-based keychain, the LaunchAgent, `sysctl` RAM detection, `open`, and the whole daemon. **Linux** also builds, and is untried and unsupported. The Go race detector was not run (needs a C compiler).

## Post-v1 (not scheduled)
- Speech to text (local STT with VAD, push-to-talk).
- Images, then video (frames plus transcript; Python sidecar if needed).
- Agent runtime: tools via MCP, scheduler, loops. (The Run entity and agent-to-agent delegation exist already, see decision 0004.) Open there: letting a waiting agent free its slot, a token or cost cap per Run, and detecting a deadlock between two chains.
- A vector database server (for example Qdrant) behind the knowledge retrieval interface; today vectors live in SQLite and are searched in memory, which is fine for thousands of facts.
- Linux support (autostart, a keychain needs a running Secret Service).

## Open decisions
- Thread tuning: thresholds and weights, safety-net size (4), see CONVERSATIONS.md.
- Knowledge: see the assumptions listed in [KNOWLEDGE.md](KNOWLEDGE.md); they were made without review and need a decision.
- Run entity and multimodal messages: deferred with the post-v1 work.
- HTTP router: standard library `net/http` was used; the question is closed.
