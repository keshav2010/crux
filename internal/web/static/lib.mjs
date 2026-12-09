// Pure helpers for the Crux web UI. They never touch the DOM or the network, so they can be
// tested with Node (see lib.test.mjs).

// SSEParser turns chunks of a Server-Sent Events stream into complete events. Chunks can split
// an event anywhere, so it buffers until a blank line ends the event.
export class SSEParser {
  constructor() {
    this.buf = "";
  }

  feed(text) {
    this.buf += text.replace(/\r\n/g, "\n");
    const events = [];
    let i;
    while ((i = this.buf.indexOf("\n\n")) >= 0) {
      const block = this.buf.slice(0, i);
      this.buf = this.buf.slice(i + 2);
      let event = "message";
      const data = [];
      for (const line of block.split("\n")) {
        if (line.startsWith("event:")) event = line.slice(6).trim();
        else if (line.startsWith("data:")) data.push(line.slice(5).replace(/^ /, ""));
      }
      if (data.length) events.push({ event, data: data.join("\n") });
    }
    return events;
  }
}

const LEADING = /^\s*@agent:([A-Za-z0-9][A-Za-z0-9_-]*)/;

// leadingAgent returns the agent a message is routed to by a mention at its very start, or
// null. It follows the same rule as the CLI: only a leading mention routes.
export function leadingAgent(text) {
  const m = LEADING.exec(text);
  return m ? m[1] : null;
}

// sendTarget decides the explicit agent to send a message to. A leading @agent: mention is left
// to the engine to route (so the UI behaves like `crux ask`); otherwise the agent being viewed
// receives the message.
export function sendTarget(text, selected) {
  return leadingAgent(text) ? undefined : selected || undefined;
}

// mentionAt finds an @agent: token that ends at the cursor, for autocompletion.
// It returns { start, query } where start is the index of the "@", or null.
export function mentionAt(text, cursor) {
  const before = text.slice(0, cursor);
  const m = /(^|[^A-Za-z0-9\\])@agent:([A-Za-z0-9_-]*)$/.exec(before);
  if (!m) return null;
  return { start: before.length - m[2].length - "@agent:".length, query: m[2] };
}

// applyMention replaces the token being typed with the chosen agent, followed by a space
// (reusing the one already there), and puts the cursor after it.
export function applyMention(text, cursor, mention, name) {
  const rest = text.slice(cursor);
  const head = text.slice(0, mention.start) + "@agent:" + name;
  if (/^\s/.test(rest)) return { text: head + rest, cursor: head.length + 1 };
  return { text: head + " " + rest, cursor: head.length + 1 };
}

// filterAgents returns the agents whose name starts with the query, then those that contain it.
export function filterAgents(agents, query) {
  const q = query.toLowerCase();
  const starts = agents.filter((a) => a.name.toLowerCase().startsWith(q));
  const contains = agents.filter((a) => !a.name.toLowerCase().startsWith(q) && a.name.toLowerCase().includes(q));
  return [...starts, ...contains];
}

// stateInfo describes an agent's derived state for display.
export function stateInfo(state) {
  switch (state) {
    case "ready":
      return { label: "ready", level: "ok" };
    case "degraded":
      return { label: "using a backup model", level: "warn" };
    case "unavailable":
      return { label: "model unavailable", level: "bad" };
    default:
      return { label: state || "unknown", level: "warn" };
  }
}

// timeLabel formats a timestamp relative to now ("just now", "5 min ago", "Dec 3, 14:05").
export function timeLabel(iso, now = new Date()) {
  const t = new Date(iso);
  if (Number.isNaN(t.getTime())) return "";
  const secs = Math.round((now - t) / 1000);
  if (secs < 45) return "just now";
  if (secs < 3600) return `${Math.round(secs / 60)} min ago`;
  if (t.toDateString() === now.toDateString()) {
    return t.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  }
  return t.toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
}

// errorText extracts the message of an API error body, falling back to the HTTP status.
export function errorText(status, bodyText) {
  try {
    const body = JSON.parse(bodyText);
    if (body && body.error && body.error.message) return body.error.message;
  } catch {
    /* not JSON */
  }
  return `request failed (${status})`;
}

// tokenFromHash reads "#token=..." from a URL fragment.
export function tokenFromHash(hash) {
  const m = /(?:^#|&)token=([A-Za-z0-9._~-]+)/.exec(hash || "");
  return m ? m[1] : null;
}

// splitBlocks splits message text into plain text and fenced code blocks (```lang ... ```), so
// the UI can show code in a box. An unclosed fence (a reply that is still streaming, or was cut
// off) is treated as code up to the end.
export function splitBlocks(text) {
  const out = [];
  const lines = String(text ?? "").split("\n");
  let buf = [];
  let code = null; // { lang, lines }
  const flush = () => {
    const t = buf.join("\n");
    if (t.trim() !== "") out.push({ kind: "text", text: t.replace(/^\n+|\n+$/g, "") });
    buf = [];
  };
  for (const line of lines) {
    const fence = /^\s*```\s*([A-Za-z0-9_+#.-]*)\s*$/.exec(line);
    if (code) {
      if (fence && fence[1] === "") {
        out.push({ kind: "code", lang: code.lang, text: code.lines.join("\n") });
        code = null;
      } else code.lines.push(line);
    } else if (fence) {
      flush();
      code = { lang: fence[1], lines: [] };
    } else buf.push(line);
  }
  if (code) out.push({ kind: "code", lang: code.lang, text: code.lines.join("\n") });
  else flush();
  return out;
}

// inlineCode splits a line of text on `code` spans: [{ code: false, text }, { code: true, text }].
export function inlineCode(text) {
  const out = [];
  const re = /`([^`\n]+)`/g;
  let last = 0;
  let m;
  while ((m = re.exec(text))) {
    if (m.index > last) out.push({ code: false, text: text.slice(last, m.index) });
    out.push({ code: true, text: m[1] });
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push({ code: false, text: text.slice(last) });
  return out;
}

// formatTokens writes a token count briefly: 950, 1.2k, 12k.
export function formatTokens(n) {
  if (!Number.isFinite(n)) return "–";
  if (n < 1000) return String(Math.round(n));
  return n < 10000 ? `${(n / 1000).toFixed(1)}k` : `${Math.round(n / 1000)}k`;
}

// usageSegments says what the prompt's tokens were spent on, in the order they appear in the
// prompt. Each has a key (for its colour), a label and a token count; empty ones are left out.
export function usageSegments(stats) {
  const kinds = [
    ["persona", "Persona"],
    ["facts", "Known about you"],
    ["linked", "Related discussions"],
    ["summary", "Thread summary"],
    ["abbreviated", "Abbreviated history"],
  ];
  const parts = stats.parts || [];
  const segs = kinds.map(([key, label]) => ({ key, label, tokens: parts.filter((p) => p.kind === key).reduce((n, p) => n + p.tokens, 0) }));
  const msgs = stats.messages || [];
  segs.push({ key: "thread", label: "Thread messages", tokens: msgs.filter((m) => m.source === "thread").reduce((n, m) => n + m.tokens, 0) });
  segs.push({ key: "safety", label: "Safety-net messages", tokens: msgs.filter((m) => m.source === "safety").reduce((n, m) => n + m.tokens, 0) });
  return segs.filter((s) => s.tokens > 0);
}

// outcomeLabel describes where the thread engine placed the message.
export function outcomeLabel(snap) {
  let label;
  switch (snap.outcome) {
    case "continue":
      label = "Continued an existing thread";
      break;
    case "start":
      label = "Started a new thread";
      break;
    case "join":
      label = `Joined ${(snap.parents || []).length || "several"} earlier threads`;
      break;
    default:
      label = snap.outcome ? `Thread: ${snap.outcome}` : "Thread unknown";
  }
  return snap.degraded ? `${label} (without embeddings)` : label;
}

// percent returns part/whole as a number from 0 to 100 (0 when whole is 0).
export function percent(part, whole) {
  return whole > 0 ? Math.min(100, Math.max(0, (part / whole) * 100)) : 0;
}

// promptText renders a snapshot as plain text, for copying: the system prompt, then each message.
export function promptText(snap) {
  const lines = ["# System", snap.system || "", ""];
  for (const m of snap.stats?.messages || []) lines.push(`# ${m.role}`, m.content, "");
  return lines.join("\n").trimEnd() + "\n";
}

// hueFor picks a stable colour hue (0-359) for a name, for avatars.
export function hueFor(name) {
  let h = 0;
  for (const ch of String(name)) h = (h * 31 + ch.codePointAt(0)) % 360;
  return h;
}

// --- runs: units of work given to agents (see docs/decisions/0004-runs-and-delegation.md) ---

const RUN_STATUS = {
  awaiting_approval: { label: "needs your approval", level: "warn", active: true },
  queued: { label: "waiting its turn", level: "plain", active: true },
  running: { label: "working", level: "ok", active: true },
  waiting: { label: "waiting for another agent", level: "warn", active: true },
  done: { label: "done", level: "ok", active: false },
  failed: { label: "failed", level: "bad", active: false },
  cancelled: { label: "cancelled", level: "plain", active: false },
};

// runStatusInfo gives a status a plain-language label and a badge level (ok, warn, bad, plain).
export function runStatusInfo(status) {
  return RUN_STATUS[status] || { label: String(status), level: "plain", active: false };
}

export const isActiveRun = (r) => runStatusInfo(r.status).active;

// runAge says how long ago an ISO time was: "5s", "3m", "2h".
export function runAge(iso, now = Date.now()) {
  const s = Math.max(0, Math.round((now - new Date(iso).getTime()) / 1000));
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  return `${Math.floor(s / 3600)}h`;
}

// layoutRuns arranges runs as a forest for drawing: a run goes one column right of the run that is
// waiting on it, and every run gets its own row (children follow their parent). A run whose parent
// is not in the list is a root. edges point from the waiting run to the run it waits on. Roots are
// ordered oldest first unless options.rootOrder (a sort comparator) says otherwise.
export function layoutRuns(runs, options = {}) {
  const byId = new Map(runs.map((r) => [r.id, r]));
  const kids = new Map();
  const roots = [];
  const order = (a, b) => (a.created_at < b.created_at ? -1 : a.created_at > b.created_at ? 1 : a.id < b.id ? -1 : 1);
  for (const r of [...runs].sort(order)) {
    if (r.parent_run_id && byId.has(r.parent_run_id)) {
      if (!kids.has(r.parent_run_id)) kids.set(r.parent_run_id, []);
      kids.get(r.parent_run_id).push(r);
    } else roots.push(r);
  }
  if (options.rootOrder) roots.sort(options.rootOrder);
  const nodes = [];
  const edges = [];
  let row = 0;
  const place = (r, col) => {
    nodes.push({ run: r, col, row: row++ });
    for (const k of kids.get(r.id) || []) {
      edges.push({ from: r.id, to: k.id });
      place(k, col + 1);
    }
  };
  for (const r of roots) place(r, 0);
  return { nodes, edges, rows: row, cols: nodes.reduce((m, n) => Math.max(m, n.col + 1), 0) };
}

// agentLoad sums up, for each agent name, what it is doing and what is lined up behind it.
export function agentLoad(runs, names) {
  const out = new Map(names.map((n) => [n, { name: n, current: null, queued: [], approvals: [] }]));
  for (const r of runs) {
    const a = out.get(r.agent);
    if (!a) continue;
    if (r.status === "running" || r.status === "waiting") a.current = r;
    else if (r.status === "queued") a.queued.push(r);
    else if (r.status === "awaiting_approval") a.approvals.push(r);
  }
  return [...out.values()];
}

// mergeRun adds or replaces a run in a list keyed by id, keeping newest first.
export function mergeRun(runs, run) {
  const rest = runs.filter((r) => r.id !== run.id);
  rest.push(run);
  rest.sort((a, b) => (a.created_at < b.created_at ? 1 : a.created_at > b.created_at ? -1 : 0));
  return rest;
}

// requesterLabel says who asked for a run.
export function requesterLabel(run) {
  if (!run.requester || run.requester === "user") return "you";
  return run.requester_name ? `agent ${run.requester_name}` : "another agent";
}

// limitTrees keeps whole trees of runs (a run with everything it waited on): every tree that still
// has an unfinished run, then the newest finished ones, up to max trees in all.
export function limitTrees(runs, max) {
  const byId = new Map(runs.map((r) => [r.id, r]));
  const rootOf = (r) => {
    let x = r;
    while (x.parent_run_id && byId.has(x.parent_run_id)) x = byId.get(x.parent_run_id);
    return x.id;
  };
  const trees = new Map();
  for (const r of runs) {
    const k = rootOf(r);
    if (!trees.has(k)) trees.set(k, []);
    trees.get(k).push(r);
  }
  const list = [...trees.entries()].map(([id, rs]) => ({ rs, active: rs.some(isActiveRun), created: byId.get(id).created_at }));
  list.sort((a, b) => Number(b.active) - Number(a.active) || (a.created < b.created ? 1 : a.created > b.created ? -1 : 0));
  const kept = [];
  for (const t of list) if (t.active || kept.length < max) kept.push(t);
  return kept.flatMap((t) => t.rs);
}

// Where a piece of the prompt came from, so the inspector can tag what an AI wrote.
//   you   - written by you (or by a person)
//   ai    - generated by a language model
//   rules - built by Crux with plain rules, no AI
export const ORIGINS = {
  you: { label: "Written by you", short: "YOU" },
  ai: { label: "Written by AI", short: "AI" },
  rules: { label: "Built by rules, no AI", short: "RULES" },
};

const PART_INFO = {
  persona: { origin: "you", why: "Who the agent is. Always sent first and never cut." },
  facts: {
    origin: "ai",
    why: "What Crux learned about you in earlier chats, the most relevant to this message first. A model extracts these after each reply; facts you added by hand are mixed in.",
  },
  linked: { origin: "ai", why: "Short summaries of related earlier threads, written by the agent's model." },
  summary: {
    origin: "ai",
    why: "A summary of the earlier part of this thread, written by the agent's model. If the model was unavailable, Crux builds a rule-based extract instead.",
  },
  abbreviated: { origin: "rules", why: "Older messages that did not fit, squeezed into short notes by a fixed rule. No model is involved." },
};

// partInfo returns the origin and a one-line reason for a system-prompt part.
export function partInfo(kind) {
  return PART_INFO[kind] || { origin: "rules", why: "" };
}

// messageOrigin says who wrote a message that was sent to the model.
export function messageOrigin(role) {
  return role === "assistant" ? "ai" : "you";
}

// layerRows lists everything that went into a prompt in the order the model reads it:
// the system-prompt parts first, then the thread messages, then the safety-net messages.
// Each row has a key, title, origin, why, tokens, count and the text(s) it holds.
export function layerRows(stats) {
  const rows = (stats.parts || []).map((p) => ({ key: p.kind, title: p.title, origin: partInfo(p.kind).origin, why: partInfo(p.kind).why, tokens: p.tokens, count: p.items || 0, text: p.text, messages: null }));
  const msgs = stats.messages || [];
  const thread = msgs.filter((m) => m.source === "thread");
  const safety = msgs.filter((m) => m.source === "safety");
  const sum = (l) => l.reduce((n, m) => n + m.tokens, 0);
  if (thread.length) rows.push({ key: "thread", title: "Recent messages from this thread", origin: null, why: "The conversation so far, word for word, oldest first. Your new message is last.", tokens: sum(thread), count: thread.length, text: "", messages: thread });
  if (safety.length) rows.push({ key: "safety", title: "Latest messages from other threads", origin: null, why: "The newest messages of this agent are always included, even from another thread, so a short follow-up still makes sense.", tokens: sum(safety), count: safety.length, text: "", messages: safety });
  return rows;
}

// formatDuration shows a span of milliseconds the way a person reads it: 850ms, 4.2s, 3m 05s.
export function formatDuration(ms) {
  if (ms == null || Number.isNaN(ms)) return "";
  if (ms < 1000) return `${Math.max(0, Math.round(ms))}ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(1)}s`;
  const m = Math.floor(ms / 60000);
  const s = Math.round((ms % 60000) / 1000);
  if (m < 60) return `${m}m ${String(s).padStart(2, "0")}s`;
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, "0")}m`;
}

// runTimes says how long a run waited in line and how long it worked. A run that has not
// started has only waited; one that has not finished is still working (took runs to now).
export function runTimes(r, now = Date.now()) {
  const created = new Date(r.created_at).getTime();
  const started = r.started_at ? new Date(r.started_at).getTime() : null;
  const finished = r.finished_at ? new Date(r.finished_at).getTime() : null;
  return {
    waited: started == null ? (finished ?? now) - created : started - created,
    took: started == null ? null : (finished ?? now) - started,
  };
}

// filterRuns narrows a run list by agent name and by group: "all", "active", "done" or "problems"
// (failed or cancelled). The newest run comes first.
export function filterRuns(list, { agent = "", group = "all" } = {}) {
  const groups = {
    all: () => true,
    active: (r) => runStatusInfo(r.status).active,
    done: (r) => r.status === "done",
    problems: (r) => r.status === "failed" || r.status === "cancelled",
  };
  const keep = groups[group] || groups.all;
  return list
    .filter((r) => (!agent || r.agent === agent) && keep(r))
    .sort((a, b) => (a.created_at < b.created_at ? 1 : a.created_at > b.created_at ? -1 : 0));
}

// barShares sizes the segments of a bar that is always full: each segment gets its share of the
// tokens used, but never less than minPct, so a tiny layer is still visible. The result adds up
// to 100. Segments with no tokens must be left out by the caller.
export function barShares(segs, minPct = 5) {
  const total = segs.reduce((n, g) => n + g.tokens, 0);
  if (!segs.length || total <= 0) return [];
  const floor = Math.min(minPct, 100 / segs.length);
  const share = segs.map((g) => Math.max((g.tokens / total) * 100, floor));
  // Take what the floors added from the segments that are above the floor, in proportion.
  let extra = share.reduce((n, v) => n + v, 0) - 100;
  const big = share.map((v, i) => (v > floor ? i : -1)).filter((i) => i >= 0);
  const room = big.reduce((n, i) => n + (share[i] - floor), 0);
  if (extra > 0 && room > 0) for (const i of big) share[i] -= (extra * (share[i] - floor)) / room;
  return share;
}
