# Entities

Decided entities only. **Run** and **Knowledge fact** are not designed yet and are intentionally absent; do not invent them.

```
Provider ──< Model >── Binding ──> Agent ──< Message
```
A provider has many models. An agent has one binding, which points at a model (and optional fallbacks). An agent has one continuous stream of messages. How messages are grouped into threads is internal to the engine (see section 5).

## 1. Provider
A connection to a source of models, for example Ollama on localhost or Anthropic with an API key.

| Field | Notes |
|---|---|
| `name` | Unique, human-readable (`ollama`, `anthropic`) |
| `type` | `ollama` or `anthropic` (more later) |
| `endpoint` | Base URL, where applicable |
| `credentials` | Reference to the OS keychain entry. Never stored in config or logs |
| `health` | Derived from periodic checks: `healthy`, `unreachable`, `auth_failed` |

## 2. Model
A shared registry entry. Models are "brains" managed by Crux. **No model belongs to an agent.**

| Field | Notes |
|---|---|
| `id` | `<provider>/<name>`, for example `ollama/llama3.2:3b`, `anthropic/claude-sonnet` |
| `provider` | The provider it comes from |
| `capabilities` | Context window, vision support, tool support |
| `cost profile` | Used for usage tracking (informational at first) |
| `health` | Derived from the provider and from the last request outcome |

There are **no aliases in v1** (decided); agents bind to a model ID.

## 3. Agent
A persistent identity: a definition plus state. It is not a running process.

| Field | Notes |
|---|---|
| `id` | Stable unique identifier |
| `name` | Unique, human-readable. Used in `@agent:<name>` |
| `persona` | System prompt / persona text |
| `is_default` | Exactly one agent is the default; created by `crux init` |
| `delegation` | `enabled` (default false) and `allow`, the agents it may hand tasks to without asking the user (see decision 0004). Anyone else needs the user's approval |
| `binding` | Exactly one (see below). **An agent always has a model** |
| `state` | **Derived, never stored**: `ready`, `degraded` (running on a fallback), `unavailable` |

Knowledge scoping per agent is intended but the knowledge model is not designed yet.

## 4. Binding (agent to model)
The entity that links an agent to a model and says what to do when the model is not available. Configured at agent creation and changeable at any time.

| Field | Notes |
|---|---|
| `agent` | The agent it belongs to (one binding per agent) |
| `model` | Primary model |
| `fallbacks` | Ordered list of alternative models. Each has `allow_remote` (default false) |
| `on_outage` | Policy for a temporary outage (see below) |
| `on_removal` | Policy when the primary model is removed from the registry |

### `on_outage` (temporary outage)
| Mode | Behaviour |
|---|---|
| `retry` | Retry the primary with backoff. If it still fails, return the "unable to serve" notice |
| `retry_then_alternative` | Retry the primary. If it still fails, answer *this request* with the best alternative. The next request starts again from the primary |
| `failover_until_recovered` | Retry the primary. If it still fails, switch to the best alternative and keep using it. A background health probe watches the primary and switches back after several consecutive healthy checks |

Retry parameters (defaults): 3 attempts, exponential backoff, 30s timeout.

### `on_removal` (primary model removed)
| Mode | Behaviour |
|---|---|
| `fail` | The agent stays but becomes `unavailable` until rebound or the model is re-added |
| `promote_fallback` | The first valid fallback becomes the primary and the change is logged |

Promotion is **permanent** (decided): the binding is rewritten, the change is logged, and the next fallback in the list moves up. No reference to the removed model is kept.

### Rules
- **Defaults** (decided): `on_outage: retry`, `on_removal: fail`. The fallback list is ordered and may be any length. They never switch models or send data elsewhere without being asked.
- **Best alternative** = the first healthy fallback, in order, that meets the request's needs (vision if images are involved, enough context window, tool support if tools are used). Others are skipped.
- **Remote fallbacks are opt-in.** Falling back from a local model to a remote one sends the conversation to a third party, so each fallback needs `allow_remote: true` to be eligible when it is remote.
- **Only transient errors are retried**: timeouts, connection refused, 5xx, 429 with retry-after. Auth failures and other 4xx errors are not outages; the agent is `unavailable` immediately with no retry.
- **Failure mid-stream**: if no output has reached the user yet, retry or fail over cleanly. If output was already streamed, mark the message `incomplete` and report the failure. Never restart silently on another model.
- **Fallbacks are validated at configuration time**: they must exist, and a warning is shown if capabilities are weaker than the primary's.
- **Attribution is always honest.** The message records the model that actually answered, and the CLI shows a short note when a fallback answered.

### The "unable to serve" notice
When an agent cannot serve a request (policy says fail, or all alternatives are exhausted), it replies without calling any LLM:

`Agent <name> unable to serve request: underlying model <model> is <reason>.`

where `<reason>` is `removed`, `unreachable`, `auth_failed`, and so on. It is a **system notice**, not an assistant message: it is returned with an error status (non-zero CLI exit code, structured error in the API), is **excluded from the context** later sent to models, and the user's message is still persisted.

### Removing a model
`crux models remove <model>` shows an **impact preview** (which agents are bound to it and what each policy will do) and requires confirmation, or `--yes`. It is not blocked.

### Agent state (derived)
- `ready`: primary model healthy.
- `degraded`: serving through a fallback.
- `unavailable`: no usable model and the policy says fail.
Re-adding the model or rebinding restores `ready` automatically.

## 5. Conversation (internal, engine-managed)
**Not a user-facing concept.** Users never create, select, name, group or manage conversations. They just talk to an agent, and the engine decides internally whether a message continues something already being discussed or starts something new. Internally each agent has a graph of **threads**: a message continues a thread, starts a new one, or joins several (structural parent edges, not AI-merged text). The model is defined in [CONVERSATIONS.md](CONVERSATIONS.md). Do not build any user-facing conversation commands or flags.

## 6. Message
A single string.

| Field | Notes |
|---|---|
| `id` | Unique |
| `agent` | The agent whose message stream it belongs to |
| `role` | `user`, `assistant`, or `notice` (system notice, excluded from model context) |
| `content` | **A single string.** Stored exactly as written or produced |
| `target_agent` | On user messages: the agent the message was routed to. Stored as metadata, never as text prefixed onto `content` |
| `mentions` | On user messages: parsed `@kind:value` references (derived from `content`) |
| `model` | On assistant messages: the model that actually produced it (may be a fallback) |
| `status` | `complete` or `incomplete` (stream cut short) |
| `source` | On user messages: empty if the user wrote it, or `agent:<id>` for a task another agent delegated |
| `run_id` | The Run (below) the message belongs to, if any |
| `created_at` | |

Multimodal content (images, audio, video) is out of scope for the message for now. When it is added it will be a deliberate change to this entity.

## 7. Knowledge fact
One thing learned about the user, scoped to an agent. Designed during M4; the details and the assumptions behind them are in [KNOWLEDGE.md](KNOWLEDGE.md).

| Field | Notes |
|---|---|
| `id` | Unique |
| `scope` / `agent_id` | `agent:<id>`: an agent only knows what it learned itself |
| `content` | One self-contained statement |
| `source` | `learned` (extracted automatically) or `user` (added by hand) |
| `confidence` | 0 to 1; user-added facts are 1 |
| `source_message_id` | The message it was learned from, if any |
| vector | The embedding and the model that made it (never returned by the API) |

## Thread (internal)
Not user-facing; defined in [CONVERSATIONS.md](CONVERSATIONS.md). Fields: agent, vector, summary cache with the last message it covers, parent threads (for joins), activity time.

## 8. Run
One unit of work given to one agent: a message a user sent, or a task another agent delegated. Added after v1 ([decision 0004](decisions/0004-runs-and-delegation.md)).

| Field | Notes |
|---|---|
| `id` | Unique (`run_...`) |
| `agent` | The agent doing the work |
| `requester` | `user`, or `agent:<id>` |
| `parent_run` | The Run waiting on this one, if any; `depth` counts the delegations above it |
| `task` | A short preview of what was asked |
| `input_message`, `output_message` | The task message and the reply, once they exist |
| `status` | `awaiting_approval`, `queued`, `running`, `waiting` (blocked on a child Run), `done`, `failed`, `cancelled` |
| `error` | Why it failed or was cancelled |
| `created_at`, `started_at`, `finished_at` | |

An agent works on one Run at a time; the others wait in `queued`. A Run is recorded in the store, so the Activity view and `crux runs` can show what is waiting on whom; the newest 500 finished Runs per agent are kept.

## Not decided yet
- Multimodal messages (the message is a single string).