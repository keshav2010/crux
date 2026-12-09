# Scope

## What Crux is
A local-first AI engine: an always-running daemon with an HTTP API, a CLI and a minimal web UI. It owns the conversation, the context sent to models, and what is learned about the user. Models (local or remote) are interchangeable back ends. It is multi-agent by nature: you create agents, bind each to a model, and talk to them.

Core promise: **you just talk. Conversations, context windows and model details are managed behind the scenes.**

## v1 (decided)
1. Always-running daemon; the CLI is a thin client. Autostart at login via an opt-in command (`crux daemon install`); otherwise the daemon starts on demand.
2. Multiple agents, with a default agent created by `crux init`. Routing and references via `@agent:` mentions.
3. Provider and model registry with agent-to-model bindings and outage/removal policies (see [ENTITIES.md](ENTITIES.md)).
4. Local models via Ollama and remote models via Claude. Ollama with a small local embedding model is **required** for real use (conversation threading and knowledge); until `crux embeddings setup` is run, a built-in lexical embedder keeps Crux working.
5. Invisible conversations: the engine decides internally how messages relate; users never manage conversations.
6. Context optimisation behind the scenes (token budgeting, summaries, retrieval, prompt caching).
7. Knowledge learned **automatically** from discussions, scoped per agent, with the user able to view, edit and delete everything learned. Stored in a vector DB behind an interface.
8. Interfaces: CLI, documented local HTTP API, and a **minimal web UI** for talking to agents.
9. **Platform: Windows first, macOS added after v1** (see [decision 0005](decisions/0005-macos.md)). Linux builds but is not supported. Keep code cross-platform-friendly (no CGO).

## Not in v1 (decided)
- **Agents are conversational only.** No MCP, file access or code execution. (Added after v1 by the user's request: agents can hand tasks to other agents; see [decision 0004](decisions/0004-runs-and-delegation.md). Mentions are still only routing or references.)
- **No general tools.** Beyond the single built-in `delegate` tool (added after v1, below), agents are conversational only.
- **Reactive only.** The daemon runs all the time, but agents act only when asked: no schedules, triggers or background loops.
- **Speech to text, images and video.** Post-v1.
- Text to speech.
- Multi-user, accounts, remote hosting, cloud sync.
- Linux guarantees. macOS is supported but was built without a Mac to run it on (see decision 0005).
- Per-project knowledge scopes beyond the agent scope.
- Training or fine-tuning models.
- Agent marketplace, dynamic/temporary agents, sandboxed code execution.

## Post-v1 direction
Speech to text, then images and video; then the agent runtime (tools via MCP, scheduler, loops; the Run entity and agent-to-agent delegation already exist, see decision 0004); then more platforms.

## Principles
- **Local first.** Works with no cloud keys and no external services beyond Ollama.
- **The engine owns the conversation.** Providers never own history; adapters render it per call.
- **Transparent.** Anything learned or dropped from context must be inspectable and deletable.
- **Small interfaces, swappable parts.** Providers, stores and the vector DB sit behind interfaces.
- **One binary.** `crux` is both CLI and daemon.

## Build vs integrate
| Component | Decision |
|---|---|
| Local model serving | Integrate: Ollama (vLLM optional later) |
| Remote models | Integrate: official SDKs behind our provider interface (no gateway for now) |
| Vector search | Integrate: an embedded or local store, behind an interface |
| Relational store | Integrate: SQLite first, Postgres later |
| Tool protocol | Adopt MCP when tools arrive (post-v1) |
| Observability | Integrate: OpenTelemetry; Langfuse later |
| Agents, bindings, conversation graph, context engine, knowledge extraction | **Build** |
