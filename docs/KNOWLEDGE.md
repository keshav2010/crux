# Knowledge

How Crux learns facts about the user and brings them back into context. This was designed during implementation of M4 because the entity was still undecided; the decisions below follow the scope in [SCOPE.md](SCOPE.md) but **were not reviewed**. They are marked as assumptions so you can overrule them.

## What is decided (from SCOPE.md)
- Learning is **automatic**, from what the user discusses.
- Knowledge is **scoped per agent**. An agent only knows what it learned itself.
- The user can **view, edit and delete** everything that was learned.
- Facts are embedded and retrieved by similarity; the store is behind an interface.

## The Fact entity
`internal/fact`: one self-contained statement ("The user is allergic to peanuts") with an ID, the agent scope (`agent:<id>`), a confidence (0 to 1), a source (`learned` or `user`), the message it came from, timestamps, and its embedding vector with the model that made it.

## How it works
1. **Retrieval, before the model call.** The message embedding computed for threading is reused. The agent's facts are ranked by cosine similarity, and those at or above 0.35 (top 8) go into the context under "What you know about the user", limited to a fifth of the remaining token budget. Without an embedding, the most recent facts are used instead.
2. **Learning, after the reply, in the background.** A cheap filter skips messages that never mention the user (no "I", "my", "we" and similar). Otherwise the agent's own model is asked, through the router so the binding policy applies, to return a JSON array of durable facts, each with a confidence and an optional `replaces` ID of an existing fact it updates.
3. **Storing.** Proposals under 0.5 confidence are dropped. A proposal that replaces an existing fact of the same agent updates it in place. A near-duplicate (cosine at least 0.92, or equal text) is not stored again. At most 5 facts per turn.
4. **Review.** `crux memory list|show|add|edit|delete`, the Memory tab of the web UI, and the `/v1/knowledge` API. Edits are re-embedded. Deleted facts are gone from the next context.

## Assumptions to review
These are choices I made without asking you:
1. **Extraction costs one extra model call per qualifying message**, sent to the agent's own model. With a remote model such as Claude that means the exchange is sent again and billed. Learning can be switched off in the service configuration, but there is no user-facing switch yet.
2. **A learned fact replaces an old one in place** (no history of previous versions is kept). Deleting is permanent.
3. **No shared user-profile scope.** The scope string leaves room for one; it is not built.
4. **Thresholds** (retrieval 0.35, duplicates 0.92, confidence 0.5) are untuned guesses, like the thread thresholds.
5. **Vectors live in SQLite and are searched in memory.** There is no separate vector database; the retrieval code is the seam where one would be added.
6. **The first-person filter is a heuristic** and will miss facts stated without those words ("Peanuts make Priya ill") and sometimes waste a call.
7. Facts are not yet exported or backed up separately from the SQLite database.
