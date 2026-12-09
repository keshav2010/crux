# Conversation internals

Users never create, select, name or group conversations. They talk to an agent; the engine decides internally how each message relates to earlier discussion. This doc defines how. Everything marked **Decided** is final; **Proposed** and **Open** items are not.

## Model (Decided)
- **Per agent.** Each agent has its own graph. Agents never see each other's messages.
- **Messages are an append-only log.** Never rewritten or deleted by the engine.
- **A thread** is an internal chain of messages about one subject. Users never see threads.
- **Structure is a graph, not AI-written text.** Threads connect through structural edges.
- **Whole threads only in v1.** A new message does one of:
  - **continue** an existing thread,
  - **start** a new thread,
  - **join**: start a new thread whose parents are two or more existing threads (a node with multiple parents). Later messages continue the joined thread.
- **No mid-thread forking in v1.** Messages keep a `parent` edge (the previous message in their thread), so forking from any point can be added later without migrating data.
- **Join is structural.** Nothing is merged or rewritten. Context for a joined thread is built by walking its parents.
- **Optional cached summaries.** The engine may keep a derived summary per thread to make context cheaper. It is a cache: never the source of truth, always rebuildable from the raw messages.

## Attaching a message (Decided: rules + embeddings, no LLM)
When a message arrives, before any model call:
1. Embed the message with the local embedding model.
2. Score each candidate thread of that agent: embedding similarity to the thread's representation (rolling summary or recent messages), adjusted by a **time-gap signal** (long idle gaps make a new thread more likely) and explicit references.
3. Decide:
   - one clearly best thread above the continue threshold: **continue** it,
   - several distinct threads above the join threshold: **join** them,
   - otherwise: **start** a new thread.
4. Thresholds, weights and the time-gap curve are configuration, not constants.
5. Every decision is logged with its candidates, scores and outcome.

No LLM is involved in attaching, so the added latency is one embedding call.

## Embedding model (Decided: required)
Crux requires Ollama with a small local embedding model. It is needed from M3 (threading), not just for knowledge in M4. `crux init` and `crux doctor` check for it and help install it. Nothing is sent to a third party for embeddings.

## Building context for a model call (Decided)
Context for the agent's bound model contains, within the model's token budget:
1. the agent's persona,
2. (from M4) retrieved knowledge,
3. summaries of joined or closely related threads,
4. the current thread: recent messages in full, older ones summarised,
5. the **last few messages of the agent's whole stream regardless of thread**, as a safety net against misattachment.

Context is re-rendered for whichever model is bound at call time. Token budgeting and summarisation belong to the context engine.

## Visibility (Decided)
Developer debug view only. Attach decisions are logged and inspectable for debugging, but there is **no user feature** to see, regroup or correct threads. A debug command is reserved in [CLI.md](CLI.md), not designed.

## As built (M3)
- `internal/thread`: the engine. A message is embedded; candidate threads are the agent's 20 most recently active threads that have a vector from the same embedding model. Score = cosine similarity minus a time-gap penalty (up to 0.15, reached after 72 hours idle).
  - Threads scoring at least 0.60 and within 0.05 of the best (at most 3): **join** (a new thread with those parents).
  - Otherwise the best at or above 0.55: **continue** (its vector moves toward the message with weight 0.3).
  - Otherwise: **start**.
  - Messages of 3 words or fewer continue the latest thread without being scored ("thanks", "yes").
- **Degraded mode** (as proposed, now implemented): if no embedding is available, the message continues the latest thread (or starts the first one) and the decision is logged as degraded. The message is never failed because of this.
- Every decision, with its candidates and scores, is stored and shown by `crux debug attach <agent>` (hidden command, developer view). There is no user feature to inspect or change threads.
- `internal/contextengine`: builds each request within the bound model's window. It reserves a fifth of the window for the reply (512 to 4096 tokens) and uses 85 percent of the rest because token counts are estimates (4 characters per token). Always included: the persona and the last 4 messages of the whole stream (the safety net). Then, within fractions of what is left: knowledge, summaries of joined threads, the thread summary, and recent thread messages newest first. Whatever is dropped is abbreviated mechanically (first sentence of each message, keeping the start and the end) so its facts are not lost. If even the latest message does not fit, it is shortened, keeping its end.
- `internal/summarize`: after a reply, once a thread has 14 unsummarised messages (8 beyond the 6 newest), the agent's model folds the older ones into the thread's rolling summary. If that fails, the summary is rebuilt mechanically from the raw messages. The summary is a cache; raw messages are never deleted.
- Embeddings: `crux embeddings setup` pulls `nomic-embed-text` through Ollama and activates it. **Deviation from the decision that Ollama embeddings are required:** `crux init` configures a built-in lexical (bag-of-words) embedder so that Crux works before Ollama is set up. It is not semantic, `crux doctor` and the Status page say so, and `crux embeddings setup` replaces it. Switching models is safe: vectors from different models are never compared.

## Open
- Tune the thresholds, the time-gap curve and the safety-net size with real embeddings.
- Candidate threads are the 20 most recent; very old threads cannot be returned to by similarity.
- Mid-thread forking is not built (messages keep their `parent` edge, so it can be added).