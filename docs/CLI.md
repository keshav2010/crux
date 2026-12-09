# CLI

The CLI is a thin client of the daemon's HTTP API. It contains no business logic. If the daemon is not running, commands start it. Entities are defined in [ENTITIES.md](ENTITIES.md). Everything below is built unless marked otherwise.

## `crux ask "<message>"`
The one way to talk to agents. One-shot: sends the message, streams the reply to stdout, exits. There is no `chat` command, no `-a` flag, no `--model` flag and no conversation flags: conversations are invisible (see [CONVERSATIONS.md](CONVERSATIONS.md)).

```
crux ask "<message>" [--json] [--no-stream]
```

### Message and mentions
The message is a single string that may contain mentions of the form `@kind:value`. Only `@agent:<name|id>` exists; `@file:`, `@url:` and `@conversation:` are reserved.

- **Routing**: a message that **starts with** `@agent:<name>` goes to that agent; otherwise to the default agent.
- **Reference**: a mention anywhere else is only a reference, recorded as metadata.
- Only the **first token** can route. In `@agent:a @agent:b do x`, `a` receives it and `b` is a reference.
- `\@agent:coder` escapes a leading mention so it is plain text.
- A leading mention of an unknown agent is an **error**; it never falls back to the default agent. An inline mention of an unknown agent stays plain text.
- Mentions are parsed by the daemon, only from the message argument. The message is stored as written; the target is metadata (`target_agent_id`), never prefixed text.
- The HTTP API also takes an explicit `agent` field. With it, a leading mention is only a reference (the web UI uses this for the agent being viewed).
- **PowerShell**: an unquoted `@name` is splatting syntax. Always quote the message.

### Output contract
Reply to stdout, streamed unless `--no-stream`. `→ <agent>` and notes (such as "answered by fallback model X") go to stderr. Exit code 0 on success, 1 on failure, including when an agent is unable to serve (see the notice in ENTITIES.md).

## Setup and checks
```
crux init [--name main] [--persona ...]   create the default agent (bound to a built-in stub model)
crux doctor                               check daemon, agents, providers and embeddings; exits 1 if something fails
crux ui [--no-open]                       open the web UI (the link carries the local token in its fragment)
crux version
```

## Providers and models
```
crux providers add <type> [--name N] [--endpoint URL] [--key-stdin]   types: ollama, anthropic
crux providers list | show <name> | test <name> | remove <name>

crux models add <provider> <model> [--bind <agent>]    pulls through Ollama, or verifies a Claude model
crux models list | show <model> | test <model>
crux models remove <model> [--yes] [--purge]           shows which agents are affected first
crux models suggest                                    models that fit this machine's RAM (GPUs are not detected)
```
API keys are asked for without echo (or read from stdin with `--key-stdin`) and stored in the operating system keychain, never in a file. Removing a provider deletes its key.

## Agents
```
crux agent create <name> --model <model> [--persona ...] [--fallback <model>]... [--allow-remote <model>]...
                         [--on-outage retry|retry_then_alternative|failover_until_recovered]
                         [--on-removal fail|promote_fallback]
                         [--delegate] [--can-ask <agent>]...
crux agent edit <name> [same flags] [--clear-fallbacks]
crux agent list | show <name>
crux agent delete <name> [--yes]       the default agent cannot be deleted
```
`list` shows the derived state: `ready`, `degraded` (running on a fallback) or `unavailable`.

`--delegate` lets the agent hand tasks to other agents (`--delegate=false` turns it off; it is off by default). `--can-ask` names an agent it may ask without your approval; for any other agent a task waits for you (see Runs). `--can-ask` needs `--delegate`, and on `edit` the half you do not give is kept.

## Runs
```
crux runs [--agent A] [--all] [--limit N]    runs that have not finished (--all adds finished ones)
crux runs show <id>
crux runs cancel <id>                        a queued run is removed; a working one stops and keeps its partial reply
crux runs approve <id> [--always]            let an agent hand a task to an agent it may not ask on its own
crux runs reject <id>
```
A run is one task given to one agent: a message you sent, or a task another agent handed over. An agent does one at a time and the rest wait in line (`crux ask` says "waiting in line (N ahead)" on stderr). A delegated task for an agent that is not on the asker's allowed list waits as `awaiting_approval` until you approve or reject it, here or in the web UI; `crux ask` prints the command to run. See [decision 0004](decisions/0004-runs-and-delegation.md).

## Knowledge
```
crux memory list [--agent A] | add "<fact>" [--agent A] | show <id> | edit <id> "<text>" | delete <id> [--yes]
```

## Embeddings
```
crux embeddings status
crux embeddings setup [--provider ollama] [--model nomic-embed-text]
```

## Daemon
```
crux daemon start | stop | status | run
crux daemon install | uninstall         start the daemon at login (Windows or macOS, current user, no admin rights)
```
`run` is the foreground entry point the others use. Without `install`, the daemon simply starts on demand when a command needs it. `install` registers the executable's current path (a Run-key entry on Windows, a LaunchAgent `com.crux.daemon` in `~/Library/LaunchAgents` on macOS), so run it from the program's final location.

## Developer tools (hidden)
```
crux debug attach <agent> [--limit N]     the thread engine's decisions with candidates and scores
```

## Not built
- `crux config get|set`, `crux completion`, autostart on Linux
- Commands to view, export or delete message history (the web UI shows history read-only)
- `ask` attachments and piped stdin, `--detach`, `crux schedule`
- Model aliases (decided: not in v1)
