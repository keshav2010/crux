// Run with: node --test internal/web/static
import assert from "node:assert/strict";
import { test } from "node:test";
import {
  SSEParser,
  applyMention,
  errorText,
  filterAgents,
  agentLoad,
  isActiveRun,
  layoutRuns,
  limitTrees,
  leadingAgent,
  mergeRun,
  requesterLabel,
  runAge,
  runStatusInfo,
  mentionAt,
  sendTarget,
  stateInfo,
  timeLabel,
  tokenFromHash,
  layerRows,
  barShares,
  filterRuns,
  formatDuration,
  runTimes,
  messageOrigin,
  partInfo,
} from "./lib.mjs";

test("SSEParser handles events split across chunks", () => {
  const p = new SSEParser();
  assert.deepEqual(p.feed('event: meta\ndata: {"agent":"ma'), []);
  const evs = p.feed('in"}\n\nevent: token\ndata: {"token":"Hel"}\n\nevent: tok');
  assert.deepEqual(evs, [
    { event: "meta", data: '{"agent":"main"}' },
    { event: "token", data: '{"token":"Hel"}' },
  ]);
  assert.deepEqual(p.feed('en\ndata: {"token":"lo"}\n\n'), [{ event: "token", data: '{"token":"lo"}' }]);
});

test("SSEParser accepts CRLF and ignores comments and empty events", () => {
  const p = new SSEParser();
  const evs = p.feed(": keep-alive\n\nevent: done\r\ndata: {}\r\n\r\n");
  assert.deepEqual(evs, [{ event: "done", data: "{}" }]);
});

test("leadingAgent only matches a mention at the start", () => {
  assert.equal(leadingAgent("@agent:coder fix this"), "coder");
  assert.equal(leadingAgent("  @agent:my-agent_2 go"), "my-agent_2");
  assert.equal(leadingAgent("hi, check with @agent:coder"), null);
  assert.equal(leadingAgent("\\@agent:coder literal"), null);
  assert.equal(leadingAgent("@agent: nothing"), null);
});

test("sendTarget lets a leading mention route and otherwise targets the viewed agent", () => {
  assert.equal(sendTarget("@agent:coder hi", "main"), undefined);
  assert.equal(sendTarget("hi", "main"), "main");
  assert.equal(sendTarget("see @agent:coder", "main"), "main");
  assert.equal(sendTarget("hi", ""), undefined);
});

test("mentionAt finds the token being typed", () => {
  assert.deepEqual(mentionAt("@agent:co", 9), { start: 0, query: "co" });
  assert.deepEqual(mentionAt("ask @agent:", 11), { start: 4, query: "" });
  assert.equal(mentionAt("ask @agent:co later", 5), null); // the cursor is not at the token end
  assert.equal(mentionAt("mail me@agent:co", 16), null); // not at a token boundary
  assert.equal(mentionAt("\\@agent:co", 10), null); // escaped
  assert.equal(mentionAt("plain text", 10), null);
});

test("applyMention replaces the token and keeps the rest", () => {
  const text = "ask @agent:co please";
  const m = mentionAt(text, 13);
  assert.deepEqual(applyMention(text, 13, m, "coder"), { text: "ask @agent:coder please", cursor: 17 });
  const end = "@agent:c";
  assert.deepEqual(applyMention(end, 8, mentionAt(end, 8), "coder"), { text: "@agent:coder ", cursor: 13 });
});

test("filterAgents ranks prefix matches first", () => {
  const agents = [{ name: "scoder" }, { name: "coder" }, { name: "main" }];
  assert.deepEqual(filterAgents(agents, "co").map((a) => a.name), ["coder", "scoder"]);
  assert.deepEqual(filterAgents(agents, "").map((a) => a.name), ["scoder", "coder", "main"]);
  assert.deepEqual(filterAgents(agents, "zzz"), []);
});

test("stateInfo maps agent states to levels", () => {
  assert.equal(stateInfo("ready").level, "ok");
  assert.equal(stateInfo("degraded").level, "warn");
  assert.equal(stateInfo("unavailable").level, "bad");
  assert.equal(stateInfo(undefined).label, "unknown");
});

test("timeLabel is relative for recent times", () => {
  const now = new Date("2026-12-05T12:00:00Z");
  assert.equal(timeLabel("2026-12-05T11:59:50Z", now), "just now");
  assert.equal(timeLabel("2026-12-05T11:55:00Z", now), "5 min ago");
  assert.equal(timeLabel("not a date", now), "");
});

test("errorText prefers the API message", () => {
  assert.equal(errorText(404, '{"error":{"code":"unknown_agent","message":"unknown agent \\"x\\""}}'), 'unknown agent "x"');
  assert.equal(errorText(502, "<html>bad gateway</html>"), "request failed (502)");
});

test("tokenFromHash reads the token fragment", () => {
  assert.equal(tokenFromHash("#token=abc123"), "abc123");
  assert.equal(tokenFromHash("#x=1&token=abc123"), "abc123");
  assert.equal(tokenFromHash(""), null);
  assert.equal(tokenFromHash("#token="), null);
});

import { splitBlocks, inlineCode, formatTokens, usageSegments, outcomeLabel, percent, promptText, hueFor } from "./lib.mjs";

test("splitBlocks separates text and fenced code", () => {
  const out = splitBlocks("Here:\n```go\nfmt.Println(1)\n```\nDone");
  assert.deepEqual(out, [
    { kind: "text", text: "Here:" },
    { kind: "code", lang: "go", text: "fmt.Println(1)" },
    { kind: "text", text: "Done" },
  ]);
});

test("splitBlocks treats an unclosed fence as code and keeps plain text whole", () => {
  assert.deepEqual(splitBlocks("a\n```\nx = 1"), [{ kind: "text", text: "a" }, { kind: "code", lang: "", text: "x = 1" }]);
  assert.deepEqual(splitBlocks("just\ntext"), [{ kind: "text", text: "just\ntext" }]);
  assert.deepEqual(splitBlocks(""), []);
});

test("inlineCode finds code spans", () => {
  assert.deepEqual(inlineCode("use `go test` now"), [
    { code: false, text: "use " },
    { code: true, text: "go test" },
    { code: false, text: " now" },
  ]);
  assert.deepEqual(inlineCode("plain"), [{ code: false, text: "plain" }]);
});

test("formatTokens is brief", () => {
  assert.equal(formatTokens(950), "950");
  assert.equal(formatTokens(1234), "1.2k");
  assert.equal(formatTokens(15600), "16k");
});

test("usageSegments adds up parts and messages by source, in prompt order, without empties", () => {
  const segs = usageSegments({
    parts: [{ kind: "persona", tokens: 10 }, { kind: "facts", tokens: 5 }],
    messages: [{ source: "thread", tokens: 20 }, { source: "thread", tokens: 4 }, { source: "safety", tokens: 6 }],
  });
  assert.deepEqual(segs.map((s) => [s.key, s.tokens]), [["persona", 10], ["facts", 5], ["thread", 24], ["safety", 6]]);
});

test("outcomeLabel describes the thread decision", () => {
  assert.equal(outcomeLabel({ outcome: "continue" }), "Continued an existing thread");
  assert.equal(outcomeLabel({ outcome: "start", degraded: true }), "Started a new thread (without embeddings)");
  assert.equal(outcomeLabel({ outcome: "join", parents: ["a", "b"] }), "Joined 2 earlier threads");
});

test("percent is clamped and safe", () => {
  assert.equal(percent(1, 4), 25);
  assert.equal(percent(5, 0), 0);
  assert.equal(percent(9, 3), 100);
});

test("promptText lists the system prompt then each message", () => {
  const t = promptText({ system: "You help.", stats: { messages: [{ role: "user", content: "hi" }] } });
  assert.equal(t, "# System\nYou help.\n\n# user\nhi\n");
});

test("hueFor is stable and in range", () => {
  assert.equal(hueFor("main"), hueFor("main"));
  assert.ok(hueFor("coder") >= 0 && hueFor("coder") < 360);
});

const run = (id, over = {}) => ({ id, agent: "main", status: "running", created_at: "2026-01-01T00:00:0" + id.slice(-1) + "Z", ...over });

test("runStatusInfo uses plain words and knows which statuses are active", () => {
  assert.equal(runStatusInfo("awaiting_approval").label, "needs your approval");
  assert.equal(runStatusInfo("waiting").label, "waiting for another agent");
  assert.equal(runStatusInfo("mystery").label, "mystery");
  assert.deepEqual(["queued", "running", "waiting", "awaiting_approval"].map((s) => isActiveRun({ status: s })), [true, true, true, true]);
  assert.deepEqual(["done", "failed", "cancelled"].map((s) => isActiveRun({ status: s })), [false, false, false]);
});

test("runAge is short and never negative", () => {
  const now = Date.parse("2026-01-01T01:00:00Z");
  assert.equal(runAge("2026-01-01T00:59:55Z", now), "5s");
  assert.equal(runAge("2026-01-01T00:57:00Z", now), "3m");
  assert.equal(runAge("2025-12-31T22:00:00Z", now), "3h");
  assert.equal(runAge("2026-01-01T02:00:00Z", now), "0s");
});

test("layoutRuns puts a waited-on run one column right of its waiter, one row each", () => {
  const runs = [run("r1", { status: "waiting" }), run("r2", { parent_run_id: "r1" }), run("r3", { parent_run_id: "r2" }), run("r4")];
  const l = layoutRuns(runs);
  assert.deepEqual(l.nodes.map((n) => [n.run.id, n.col, n.row]), [["r1", 0, 0], ["r2", 1, 1], ["r3", 2, 2], ["r4", 0, 3]]);
  assert.deepEqual(l.edges, [{ from: "r1", to: "r2" }, { from: "r2", to: "r3" }]);
  assert.equal(l.rows, 4);
  assert.equal(l.cols, 3);
});

test("layoutRuns treats a run whose parent is not shown as a root", () => {
  const l = layoutRuns([run("r2", { parent_run_id: "gone" })]);
  assert.deepEqual(l.nodes.map((n) => [n.col, n.row]), [[0, 0]]);
  assert.deepEqual(l.edges, []);
  assert.deepEqual(layoutRuns([]), { nodes: [], edges: [], rows: 0, cols: 0 });
});

test("agentLoad shows what each agent is doing and what waits behind it", () => {
  const runs = [run("r1", { agent: "main", status: "waiting" }), run("r2", { agent: "coder", status: "running" }), run("r3", { agent: "coder", status: "queued" }), run("r4", { agent: "coder", status: "awaiting_approval" }), run("r5", { agent: "main", status: "done" })];
  const [main, coder, idle] = agentLoad(runs, ["main", "coder", "writer"]);
  assert.equal(main.current.id, "r1");
  assert.equal(coder.current.id, "r2");
  assert.deepEqual(coder.queued.map((r) => r.id), ["r3"]);
  assert.deepEqual(coder.approvals.map((r) => r.id), ["r4"]);
  assert.equal(idle.current, null);
});

test("mergeRun replaces by id and keeps newest first", () => {
  let runs = mergeRun([], run("r1"));
  runs = mergeRun(runs, run("r2"));
  runs = mergeRun(runs, run("r1", { status: "done" }));
  assert.deepEqual(runs.map((r) => [r.id, r.status]), [["r2", "running"], ["r1", "done"]]);
});

test("requesterLabel names who asked", () => {
  assert.equal(requesterLabel({ requester: "user" }), "you");
  assert.equal(requesterLabel({ requester: "agent:agt_1", requester_name: "main" }), "agent main");
  assert.equal(requesterLabel({ requester: "agent:agt_1" }), "another agent");
});

test("layoutRuns can order the roots newest first", () => {
  const runs = [run("r1"), run("r2"), run("r3", { parent_run_id: "r2" })];
  const newestFirst = (a, b) => (a.created_at < b.created_at ? 1 : -1);
  const l = layoutRuns(runs, { rootOrder: newestFirst });
  assert.deepEqual(l.nodes.map((n) => n.run.id), ["r2", "r3", "r1"]);
});

test("limitTrees keeps whole trees, every live one, and the newest finished ones", () => {
  const runs = [
    run("r1", { status: "done" }),
    run("r2", { status: "done" }),
    run("r3", { status: "done", parent_run_id: "r2" }),
    run("r4", { status: "running" }),
    run("r5", { status: "done" }),
  ];
  // max counts every tree: the live r4 is always kept, then the newest finished ones fill what is left
  assert.deepEqual(limitTrees(runs, 2).map((r) => r.id).sort(), ["r4", "r5"]);
  assert.deepEqual(limitTrees(runs, 3).map((r) => r.id).sort(), ["r2", "r3", "r4", "r5"]); // r2 keeps its child r3
  assert.deepEqual(limitTrees(runs, 0).map((r) => r.id), ["r4"]);
  assert.deepEqual(limitTrees([], 5), []);
});

test("partInfo tags what an AI wrote and what it did not", () => {
  assert.equal(partInfo("persona").origin, "you");
  assert.equal(partInfo("summary").origin, "ai");
  assert.equal(partInfo("linked").origin, "ai");
  assert.equal(partInfo("facts").origin, "ai");
  assert.equal(partInfo("abbreviated").origin, "rules");
  assert.equal(partInfo("unknown").origin, "rules");
});

test("messageOrigin: replies are AI, your messages are yours", () => {
  assert.equal(messageOrigin("assistant"), "ai");
  assert.equal(messageOrigin("user"), "you");
});

test("layerRows lists parts first, then thread messages, then safety-net messages", () => {
  const rows = layerRows({
    parts: [{ kind: "persona", title: "Persona", tokens: 10, text: "p" }, { kind: "summary", title: "S", tokens: 20, items: 0, text: "s" }],
    messages: [
      { id: "a", role: "user", tokens: 5, source: "thread" },
      { id: "b", role: "assistant", tokens: 7, source: "thread" },
      { id: "c", role: "user", tokens: 3, source: "safety" },
    ],
  });
  assert.deepEqual(rows.map((r) => [r.key, r.tokens, r.count]), [["persona", 10, 0], ["summary", 20, 0], ["thread", 12, 2], ["safety", 3, 1]]);
  assert.equal(rows[1].origin, "ai");
  assert.equal(layerRows({}).length, 0);
});

test("formatDuration reads like a person would", () => {
  assert.equal(formatDuration(850), "850ms");
  assert.equal(formatDuration(4200), "4.2s");
  assert.equal(formatDuration(185000), "3m 05s");
  assert.equal(formatDuration(null), "");
});

test("runTimes separates waiting from working", () => {
  const r = { created_at: "2026-01-01T00:00:00Z", started_at: "2026-01-01T00:00:03Z", finished_at: "2026-01-01T00:00:10Z" };
  assert.deepEqual(runTimes(r), { waited: 3000, took: 7000 });
  const queued = { created_at: "2026-01-01T00:00:00Z" };
  assert.deepEqual(runTimes(queued, Date.parse("2026-01-01T00:00:05Z")), { waited: 5000, took: null });
});

test("filterRuns narrows by agent and status group, newest first", () => {
  const list = [
    { id: "1", agent: "a", status: "done", created_at: "2026-01-01T00:00:01Z" },
    { id: "2", agent: "b", status: "failed", created_at: "2026-01-01T00:00:02Z" },
    { id: "3", agent: "a", status: "running", created_at: "2026-01-01T00:00:03Z" },
  ];
  assert.deepEqual(filterRuns(list).map((r) => r.id), ["3", "2", "1"]);
  assert.deepEqual(filterRuns(list, { agent: "a" }).map((r) => r.id), ["3", "1"]);
  assert.deepEqual(filterRuns(list, { group: "problems" }).map((r) => r.id), ["2"]);
  assert.deepEqual(filterRuns(list, { group: "active" }).map((r) => r.id), ["3"]);
});

test("barShares fills the bar and keeps small layers visible", () => {
  const sum = (a) => a.reduce((n, v) => n + v, 0);
  const shares = barShares([{ tokens: 7 }, { tokens: 56 }, { tokens: 55 }, { tokens: 253 }]);
  assert.ok(Math.abs(sum(shares) - 100) < 1e-9);
  assert.ok(shares.every((v) => v >= 5 - 1e-9), `a share fell under the floor: ${shares}`);
  assert.ok(shares[3] > shares[1]);
  assert.deepEqual(barShares([]), []);
  assert.deepEqual(barShares([{ tokens: 10 }]), [100]);
});
