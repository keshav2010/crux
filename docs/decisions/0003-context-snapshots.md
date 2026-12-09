# 0003: Keep what each turn sent to the model (context snapshots)

Status: accepted (requested by the user; additive)

## Context
The user wants to see, for every message, the full context the model received and statistics about it (how much of the window was used, what was included, where the message was placed). The context engine builds this per call but threw it away, and AGENTS.md says prompts are never logged at the default level.

## Decision
- After the router has opened a stream, the orchestrator saves a **context snapshot** for the turn, keyed by the user message: the exact system prompt, its labelled parts (persona, facts, joined-thread summaries, thread summary, abbreviations), the messages sent (with token counts and whether each came from the thread or the safety net), the budget numbers, the model it was built for, whether that was a fallback, and how the thread engine placed the message. If no model could be reached, the last request built is saved.
- It is stored in the local SQLite database (table `context_snapshots`, migration v4), never written to the log, and is deleted with its agent. Only the newest 500 per agent are kept, because each snapshot holds a copy of the prompt.
- `store.Store` gains `SaveContext` and `GetContext`. The API gains `GET /v1/messages/{id}/context` (the user message's ID) and `parent_id` on message views, so a reply can name its turn. Failing to save a snapshot never fails the turn.
- `contextengine.Report` became an alias of `conversation.ContextStats` and gained the part and message breakdown.

## Consequences
- Prompt text (persona, facts, history) is stored a second time, locally. Deleting an agent removes it; there is no per-message delete.
- Turns from before this change have no snapshot; the UI says so.
- The CLI has no command for it yet.
