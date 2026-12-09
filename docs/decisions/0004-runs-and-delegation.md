# 0004: Runs and agent-to-agent delegation

Status: **accepted and built.** The user asked for it, although it starts post-v1 work and changes contracts (the Run entity, the agent and message entities, the Provider interface, the API and the CLI). Verified against fakes and scripted models only; see "Not verified".

## Context
SCOPE.md ruled out agent-to-agent delegation for v1: agents only talked to the user, and `@agent:` was routing. The user wants agents to be able to give work to each other, to see in the UI what is waiting on whom and who is processing what, and to see in an agent's own chat what it was asked to do.

## Decision

### The Run entity
A **Run** is one unit of work given to one agent. Every message a user sends is a Run, and so is every task one agent hands to another.

| Field | Meaning |
|---|---|
| `id` | Run ID (`run_...`) |
| `agent_id` | the agent doing the work |
| `requester` | `user`, or `agent:<id>` for a delegated task |
| `parent_run_id` | the Run that is waiting on this one, if any |
| `depth` | how many delegations deep it is (0 for a user message) |
| `task` | a short preview (200 characters) of what was asked, for lists and the graph |
| `input_message_id`, `output_message_id` | the task message and the reply, once they exist |
| `status` | `awaiting_approval`, `queued`, `running`, `waiting`, `done`, `failed`, `cancelled` |
| `error` | why a Run is `failed` or `cancelled` |
| `created_at`, `started_at`, `finished_at` | timestamps |

`waiting` means the Run has started and is blocked on a child Run. `awaiting_approval` is a delegated Run the user has not yet allowed; it does not queue, run or take its agent's slot. The graph is a query over Runs: an arrow joins a waiting Run to the child it waits on.

### One Run at a time per agent
Each agent works on at most one Run at a time; the others wait in `queued`, first in, first out. This covers user messages too: a message to a busy agent waits in line. A Run in `waiting` keeps its agent's slot. That can stall: if A's task waits on B while B is busy with a task that waits on A, neither finishes. Cycles inside one chain are refused (below); this cross-chain case is not detected, and the user can cancel either Run. Letting a waiting agent free its slot is a later change.

### Delegation is model-driven
An agent's model decides when to hand work to another agent. Crux offers it one built-in tool, `delegate(agent, task)`:
1. The model calls `delegate`. Crux creates a child Run for that agent and puts the caller's Run in `waiting`.
2. The target agent runs the task as its own turn, with the task as a user message. Its reply goes back to the caller's model as the tool result, and the caller's Run returns to `running`.
3. If the child fails, is cancelled, is rejected or times out, the tool result says so and the caller's model decides what to do.
4. A turn may call tools at most 4 times (`maxToolRounds`) before it must answer.

The tool description lists every other agent, marked either "allowed" or "the user must approve first", and tells the model to write the task so it stands on its own. A leading `@agent:` still only routes and a mid-message mention is still only a reference; neither starts a Run for another agent.

This is **not** the MCP tool system of the post-v1 agent runtime: it is one fixed built-in tool, and the Run model does not depend on what other tools come later.

### Provider contract
`provider.Request` gains `Tools []ToolDef`; `provider.Message` gains `ToolCalls`, `ToolCallID` and `ToolName` and a `RoleTool`; `provider.Event` gains `ToolCall`. Stored data is unchanged (tool calls and results live only while a turn runs; the stored history holds the final reply). The Anthropic adapter maps this to `tools`, `tool_use` and `tool_result` blocks, and the Ollama adapter to `tools`, `tool_calls` and `role: "tool"` in `/api/chat`. A model is offered the tool only when its registry entry has `tools` set, which Ollama's `/api/show` reports and Claude always has. If a fallback model that cannot take tool messages answers mid-turn, the earlier tool exchange is flattened into plain messages for it.

### Permissions
- **Opt-in per agent.** An agent can delegate only if `delegation.enabled` is true (off for a new agent).
- **Allowlist.** `delegation.allow` lists the agents it may ask without approval (stored as IDs; the API takes names or IDs). An agent cannot allow itself. Deleting an agent removes it from every allowlist.
- **Approval for anything else.** A request for an agent not on the list creates the child Run as `awaiting_approval`. The web UI shows a popup (who wants to hand what task to whom, and whether the target runs on your computer or in the cloud) with **Allow this once**, **Always allow**, **Don't allow** and **Decide later**; the CLI has `crux runs approve|reject`. Approving moves the Run to `queued`; **always** also adds the target to the caller's allowlist. Rejecting cancels the Run with "declined by user", and the caller is told. The caller stays `waiting` meanwhile. With no answer in 10 minutes the Run is cancelled ("nobody approved it in time").
- The allowlist is the opt-in for sending a task to another agent, including one whose model is remote. The popup says so, so the user decides knowingly. (The draft proposed a separate remote check that fails before any prompt; it was dropped as redundant.)

### Guard rails
- **Depth limit 3** and **cycle refusal**: an agent already on the chain of waiting Runs cannot be asked again (the tool result tells the model). The tool is not offered at the depth limit.
- **Tool rounds and result size** replace the proposed per-Run token cap, because providers do not report token use per reply: at most 4 tool rounds per turn, and a child's reply is cut to 8000 characters in the tool result (the full reply is a message the result names).
- **Cancel** from the UI, API or CLI. Cancelling a queued Run removes it; a running one stops its model call and keeps the partial reply (`incomplete`); the Runs it started are cancelled with it (a child's context derives from its parent's). Cancelling a child does not cancel its parent: the parent's model gets "cancelled by the user".
- **Knowledge stays separate.** The target receives only the task text. Nothing is learned from a delegated task (its text says nothing about the user), and facts are still per agent.
- **Threads.** A delegated task is placed by the thread engine like any message to that agent; it is not forced into a new thread (the draft proposed that).

### Messages
`conversation.Message` gains `source` (empty for the user, `agent:<id>` for a delegated task) and `run_id`. A note (`notice`, never sent to a model) is added to the caller's chat for each delegation, naming the agent and the task. A queued message is stored when its Run starts, not before, because its thread placement and context depend on the replies ahead of it.

### API (all additive)
- `GET /v1/runs?agent=&status=a,b&requester=&parent=&limit=`, `GET /v1/runs/{id}` (with `children`), `POST /v1/runs/{id}/cancel`, `POST /v1/runs/{id}/approve` (`{"remember": bool}`), `POST /v1/runs/{id}/reject`. Run views add the agent's name and the requester's name.
- `GET /v1/events` (SSE): a `snapshot` of every unfinished Run, then a `run` event with the new state each time one changes. The subscription starts before the snapshot is read, so nothing is missed; a subscriber that falls far behind misses changes rather than slowing the daemon.
- `POST /v1/ask` stays open while the message waits, and streams `queued` events (`ahead`), `delegate` and `approval` events, and a `run_id` on `meta`; the final result has `run_id`. Cancelling a waiting ask returns the `cancelled` error code.
- Agent views, create and PATCH gain `delegation: {enabled, allow}`; message views gain `source`, `source_name` and `run_id`.

### CLI
`crux runs [--agent A] [--all]`, `crux runs show|cancel <id>`, `crux runs approve <id> [--always]`, `crux runs reject <id>`; `crux agent create|edit` gain `--delegate[=false]` and `--can-ask <agent>` (repeatable); `crux agent show` prints the delegation; `crux ask` reports queueing, delegations and approvals on stderr.

### Web UI
An **Activity** tab shows each agent's current work and queue, and the graph: a node per Run (agent, status, task, who asked, Cancel/Allow/Don't allow), an arrow from a waiting Run to the Run it waits on, live trees first. Each agent's chat window shows that agent's unfinished tasks with **Stop** or **Cancel**. A delegated task appears in the target's chat as a dashed, labelled bubble ("Task from agent main"). The approval popup appears on any tab. The Agents tab has the delegation switch and allowlist.

### Storage
Migration v5 adds `runs`; v6 adds `agents.delegation`, `messages.source`, `messages.run_id` and `runs.task`. The newest 500 finished Runs per agent are kept; Runs of a deleted agent are deleted with it. A Run still queued, running, waiting or awaiting approval when the daemon stops is marked `failed` ("daemon restarted") at the next start.

## Consequences
- Cost can grow if agents on paid models delegate on their own. The brakes are opt-in, the allowlist and approval, depth 3, cycle refusal and 4 tool rounds; there is no token or money cap.
- The model decides to delegate, so it can delegate when the user did not expect it, or fail to when they did. The Activity tab, the task shown in the target's chat and the note in the caller's chat exist so it is visible.
- Delegation works only with models that call tools. A small local model may do so badly or not at all.
- A busy agent makes its callers wait; two chains can deadlock each other (see above).
- SCOPE.md, ENTITIES.md, ARCHITECTURE.md, CLI.md and ROADMAP.md are updated for this.

## Keeping small models honest
Tried against a real `llama3.1:8b`, models failed in two ways: they wrote the call as JSON text instead of making it (sometimes with closing braces missing), and they wrote the other agent's reply themselves. Two changes follow:
- A model offered `delegate` gets a short extra system instruction (`delegateHint`) saying that the function is the only way to reach an agent and never to write another agent's reply or the call as text.
- While such a model streams, text from the first `{` is held back. If it turns out to be a `delegate` call written as text and nothing was really called yet, it is run as a call, and the text after it (the model's guess) is dropped. After a tool has run, such JSON is removed from the reply. Other text is shown as normal, but text containing `{` appears only when the reply ends.

## Not verified
- Tool calling against **Claude**. The Anthropic adapter is tested against fakes that follow the documented wire format.
- Local models other than `llama3.1:8b`. With that model, 5 of 5 consecutive varied requests (one starting with `@agent:sse`) ended in a real main → sse → coder or sse → coder chain after the changes above; with only the first change, 2 of 4 did. A model can still ignore the tool or write an agent's reply itself.
- How well a real model writes self-contained tasks.
- The deadlock between two chains is described, not reproduced.
