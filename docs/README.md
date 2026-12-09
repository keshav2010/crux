# Crux docs

| Doc | Purpose |
|---|---|
| [SCOPE.md](SCOPE.md) | What Crux is, what is in and out of scope, per phase |
| [ENTITIES.md](ENTITIES.md) | Decided entities (provider, model, agent, binding, conversation, message) and binding policy |
| [CONVERSATIONS.md](CONVERSATIONS.md) | How the engine groups messages internally (threads, joins, context assembly) |
| [KNOWLEDGE.md](KNOWLEDGE.md) | How facts are learned and retrieved, and the assumptions made without review |
| [CLI.md](CLI.md) | Command reference, mention rules, output contract |
| [ARCHITECTURE.md](ARCHITECTURE.md) | Components, repo layout, contracts, key flows |
| [ROADMAP.md](ROADMAP.md) | Milestones with acceptance criteria |
| [AGENTS.md](AGENTS.md) | Rules and workflow for coding agents working in this repo |
| [decisions/](decisions/) | Architecture decision records (one file per decision) |

Keep these docs current. If code and docs disagree, fix whichever is wrong in the same change. Anything listed as "not decided" or "reserved" must not be implemented until the human decides it.
