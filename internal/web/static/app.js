// Crux web UI: talks to the same local HTTP API as the CLI. No framework, no build step.
import {
  SSEParser,
  agentLoad,
  applyMention,
  errorText,
  filterAgents,
  formatTokens,
  hueFor,
  inlineCode,
  isActiveRun,
  layoutRuns,
  limitTrees,
  leadingAgent,
  mentionAt,
  mergeRun,
  outcomeLabel,
  percent,
  promptText,
  requesterLabel,
  runAge,
  runStatusInfo,
  sendTarget,
  splitBlocks,
  stateInfo,
  timeLabel,
  tokenFromHash,
  usageSegments,
  ORIGINS,
  barShares,
  filterRuns,
  formatDuration,
  runTimes,
  layerRows,
  messageOrigin,
} from "./lib.mjs";

const $ = (sel) => document.querySelector(sel);

// el builds a DOM node. Text is always inserted as text (never as HTML).
function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === "class") node.className = v;
    else if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
    else if (v === true) node.setAttribute(k, "");
    else if (v !== false && v != null) node.setAttribute(k, v);
  }
  for (const c of children.flat()) {
    if (c == null || c === false) continue;
    node.append(c.nodeType ? c : document.createTextNode(String(c)));
  }
  return node;
}

// setKids replaces a node's children, skipping null and false (replaceChildren would write them as the text "null").
function setKids(node, ...kids) {
  node.replaceChildren(...kids.flat().filter((k) => k != null && k !== false));
}

// icon builds a small inline SVG (stroked with the current text colour). Inline SVG is used because
// the page's content security policy does not allow data: images.
function icon(...paths) {
  const NS = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(NS, "svg");
  for (const [k, v] of Object.entries({ viewBox: "0 0 24 24", fill: "none", stroke: "currentColor", "stroke-width": "2", "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true" })) svg.setAttribute(k, v);
  for (const d of paths) {
    const p = document.createElementNS(NS, "path");
    p.setAttribute("d", d);
    svg.append(p);
  }
  return svg;
}
const ICONS = {
  sun: ["M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8z", "M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"],
  moon: ["M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z"],
  send: ["M12 19V5M5 12l7-7 7 7"],
};

// --- theme: light or dark, remembered in this browser (theme.js applies it before first paint) ---
function applyTheme(theme, save = true) {
  document.documentElement.dataset.theme = theme;
  if (save) {
    try {
      localStorage.setItem("crux-theme", theme);
    } catch {
      /* private mode: the choice just lasts for this visit */
    }
  }
  // Show the icon of the theme a click switches to.
  $("#theme").replaceChildren(icon(...(theme === "dark" ? ICONS.sun : ICONS.moon)));
}

// --- sign-in: the CLI opens this page with the local token in the URL fragment ---
const fromHash = tokenFromHash(location.hash);
if (fromHash) {
  sessionStorage.setItem("crux-token", fromHash);
  history.replaceState(null, "", location.pathname + location.search); // keep the token out of the address bar
}
const token = sessionStorage.getItem("crux-token");

const state = {
  agents: [],
  selected: null,
  history: {}, // agent name -> messages
  pending: null, // the turn being sent: { agent, userId, user, reply, notice, model, fallback, error }
  tab: "chat",
  sending: false,
  menu: { items: [], index: 0, mention: null },
};

// --- API ---

function authHeaders(extra = {}) {
  return { Authorization: `Bearer ${token}`, ...extra };
}

async function api(path, { method = "GET", body } = {}) {
  const resp = await fetch(path, {
    method,
    headers: authHeaders(body ? { "Content-Type": "application/json" } : {}),
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await resp.text();
  if (resp.status === 401) {
    showBanner("The page is not signed in. Run `crux ui` to open it with the right link.");
    throw new Error("not signed in");
  }
  if (!resp.ok) throw new Error(errorText(resp.status, text));
  return text ? JSON.parse(text) : null;
}

// askStream sends a message and calls onEvent(kind, data) for every streamed event.
async function askStream(message, agent, onEvent) {
  const resp = await fetch("/v1/ask", {
    method: "POST",
    headers: authHeaders({ "Content-Type": "application/json" }),
    body: JSON.stringify({ message, stream: true, agent }),
  });
  if (!resp.ok) throw new Error(errorText(resp.status, await resp.text()));
  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  const parser = new SSEParser();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    for (const ev of parser.feed(decoder.decode(value, { stream: true }))) {
      let data;
      try {
        data = JSON.parse(ev.data);
      } catch {
        continue;
      }
      if (ev.event === "error") throw new Error(data?.error?.message || "the daemon reported an error");
      onEvent(ev.event, data);
    }
  }
}

// streamPost POSTs a JSON body to an endpoint that answers with Server-Sent Events (model installs,
// embedding setup) and calls onEvent(kind, data) for each event. An "error" event throws.
async function streamPost(path, body, onEvent) {
  const resp = await fetch(path, { method: "POST", headers: authHeaders({ "Content-Type": "application/json" }), body: JSON.stringify(body) });
  if (!resp.ok) throw new Error(errorText(resp.status, await resp.text()));
  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  const parser = new SSEParser();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    for (const ev of parser.feed(decoder.decode(value, { stream: true }))) {
      let data;
      try {
        data = JSON.parse(ev.data);
      } catch {
        continue;
      }
      if (ev.event === "error") throw new Error(data?.error?.message || "the daemon reported an error");
      onEvent(ev.event, data);
    }
  }
}

// --- connection and banner ---

function setConnected(ok) {
  const c = $("#conn");
  c.textContent = ok ? "connected" : "daemon not reachable";
  c.className = "conn " + (ok ? "ok" : "bad");
}

function showBanner(text) {
  const b = $("#banner");
  b.textContent = text;
  b.classList.remove("hidden");
}

function hideBanner() {
  $("#banner").classList.add("hidden");
}

// --- agents ---

async function loadAgents() {
  try {
    state.agents = await api("/v1/agents");
    setConnected(true);
    hideBanner();
  } catch (e) {
    setConnected(false);
    return;
  }
  if (!state.selected || !state.agents.some((a) => a.name === state.selected)) {
    const def = state.agents.find((a) => a.is_default) || state.agents[0];
    state.selected = def ? def.name : null;
    if (state.selected) await loadHistory(state.selected);
  }
  renderAgents();
  renderChatTitle();
  if (state.tab === "setup" || state.tab === "agents") refreshAll();
}

function agentByName(name) {
  return state.agents.find((a) => a.name === name);
}

function renderAgents() {
  const list = $("#agent-list");
  list.replaceChildren(
    ...state.agents.map((a) => {
      const info = stateInfo(a.state);
      return el(
        "li",
        {},
        el(
          "button",
          { class: "agent-btn" + (a.name === state.selected ? " active" : ""), onclick: () => selectAgent(a.name) },
          el("span", { class: "agent-name" }, a.name),
          a.is_default ? el("span", { class: "badge plain" }, "default") : null,
          a.state !== "ready" ? el("span", { class: `badge ${info.level}` }, info.label) : null,
          el("span", { class: "agent-meta" }, a.model)
        )
      );
    })
  );
  // On a narrow screen the side list is hidden, so the same choice is offered as a dropdown.
  const sel = $("#agent-select");
  sel.replaceChildren(...state.agents.map((a) => el("option", { value: a.name }, a.name)));
  if (state.selected) sel.value = state.selected;
}

function renderChatTitle() {
  const a = agentByName(state.selected);
  const title = $("#chat-title");
  if (!a) {
    title.textContent = "No agents yet. Run `crux init` in a terminal.";
    return;
  }
  const info = stateInfo(a.state);
  title.replaceChildren(a.name, el("span", { class: `badge ${info.level}` }, info.label), el("span", { class: "muted" }, ` · ${a.model}`));
  // Someone who has not connected a real AI yet should know why every answer is an echo.
  $("#chat-callout").classList.toggle("hidden", !a.model.startsWith("stub/"));
  renderAgentTasks();
}

async function selectAgent(name) {
  if (name === state.selected) return;
  state.selected = name;
  state.pending = state.pending && state.pending.agent === name ? state.pending : null;
  renderAgents();
  renderChatTitle();
  // Always reload: another agent may have handed this one a task since it was last shown.
  await loadHistory(name);
  renderMessages();
  updateHint();
}

async function loadHistory(name) {
  try {
    state.history[name] = await api(`/v1/agents/${encodeURIComponent(name)}/messages?limit=100`);
  } catch (e) {
    state.history[name] = [];
  }
}

// --- messages ---

function renderMessages() {
  const box = $("#messages");
  const history = state.history[state.selected] || [];
  const nodes = history.map((m) => messageNode(m));

  const p = state.pending;
  if (p && p.agent === state.selected) {
    if (!history.some((m) => m.id === p.userId)) nodes.push(messageNode({ role: "user", content: p.user, created_at: new Date().toISOString() }));
    if (p.notice) nodes.push(messageNode({ role: "notice", content: p.notice }));
    else if (p.error) nodes.push(messageNode({ role: "notice", content: p.error }));
    else nodes.push(pendingReplyNode(p));
  }
  if (nodes.length === 0) {
    nodes.push(emptyState());
  }
  const nearBottom = box.scrollHeight - box.scrollTop - box.clientHeight < 80;
  box.replaceChildren(...nodes);
  if (nearBottom || p) box.scrollTop = box.scrollHeight;
}

const EXAMPLES = ["Explain what a token is, in simple terms", "Give me three ideas for a weekend project", "Help me write a polite email declining an invitation"];

// emptyState greets a new conversation and offers things to try.
function emptyState() {
  if (!state.selected) return el("div", { class: "empty" }, "");
  return el(
    "div",
    { class: "empty" },
    avatarNode(state.selected),
    el("h3", {}, `Say hello to ${state.selected}`),
    el("p", {}, "Type a message below. Not sure what to ask? Try one of these:"),
    el(
      "div",
      { class: "examples" },
      ...EXAMPLES.map((t) =>
        el("button", { class: "example", type: "button", onclick: () => ($("#input").value = t, $("#input").focus(), updateHint(), autosize()) }, t)
      )
    ),
    el("p", { class: "tiny muted" }, "Tip: start a message with ", el("code", {}, "@agent:name"), " to talk to a different agent. Click the small ", el("span", { class: "info-demo" }, "i"), " under any message to see what was sent to the model.")
  );
}

// avatarNode is a small coloured tile with the agent's initial.
function avatarNode(name) {
  const a = el("div", { class: "avatar", "aria-hidden": "true" }, (name || "?").slice(0, 1).toUpperCase());
  const h = hueFor(name || "?");
  a.style.background = `linear-gradient(135deg, hsl(${h} 70% 58%), hsl(${(h + 40) % 360} 70% 50%))`;
  return a;
}

// contentNodes shows message text: paragraphs, `inline code` and fenced code blocks.
function contentNodes(text) {
  return splitBlocks(text).map((b) => {
    if (b.kind === "code") return el("pre", { class: "code" }, el("code", {}, b.text));
    return el("p", {}, ...inlineCode(b.text).map((s) => (s.code ? el("code", {}, s.text) : s.text)));
  });
}

// infoButton opens the context inspector for the turn that started with the user message userMsgId.
function infoButton(userMsgId) {
  return el("button", { class: "info-btn", type: "button", title: "What was sent to the model", "aria-label": "Show what was sent to the model", onclick: (e) => openInspector(userMsgId, e.currentTarget) }, "i");
}

function messageNode(m) {
  const meta = [];
  if (m.role === "assistant" && m.model) meta.push(m.model);
  if (m.role === "assistant" && m.status === "incomplete") meta.push("cut off");
  if (m.created_at && m.role !== "notice") meta.push(timeLabel(m.created_at));
  // A reply or notice points at the user message that started its turn; that message keys the context.
  const turnId = m.role === "user" ? m.id : m.parent_id;
  const row = el("div", { class: "meta" }, meta.length ? el("span", {}, meta.join(" · ")) : null, turnId ? infoButton(turnId) : null);
  const bubble = el("div", { class: "bubble" }, ...contentNodes(m.content));
  // A task another agent handed over is labelled, so it is never mistaken for something you wrote.
  const from = m.role === "user" && m.source ? el("div", { class: "from-agent" }, `Task from ${m.source_name ? "agent " + m.source_name : "another agent"}`, m.run_id ? el("a", { href: "#", "data-goto": "activity" }, "see it in Activity") : null) : null;
  if (m.role === "notice" && m.run_id) row.append(el("a", { href: "#", class: "notice-link", "data-goto": "activity" }, "see it in Activity"));
  const body = el("div", {}, from, bubble, row.childNodes.length ? row : null);
  return el("div", { class: `msg ${m.role}${m.source ? " delegated" : ""}` }, m.role === "assistant" ? avatarNode(state.selected) : null, body);
}

function pendingReplyNode(p) {
  const meta = p.fallback && p.model ? `answered by fallback model ${p.model}` : p.model || "";
  const waiting = p.queued > 0 && !p.reply ? el("p", { class: "muted" }, `${p.agent} is busy. Your message is waiting in line (${p.queued} ahead of it).`) : null;
  const handoffs = (p.delegations || []).map((d) => el("div", { class: "handoff" }, `Asked agent ${d.agent}: ${d.text}`));
  return el(
    "div",
    { class: "msg assistant" },
    avatarNode(p.agent),
    el("div", {}, ...handoffs, el("div", { class: "bubble" + (p.done ? "" : " cursor") }, ...(waiting ? [waiting] : p.reply ? contentNodes(p.reply) : [el("p", {}, "")])), meta ? el("div", { class: "meta" }, meta) : null)
  );
}

// --- context inspector: what one turn sent to the model ---

let inspectorOpener = null;
let inspectorSnap = null;

async function openInspector(userMsgId, opener) {
  inspectorOpener = opener || null;
  inspectorSnap = null;
  $("#scrim").classList.remove("hidden");
  $("#inspector").classList.remove("hidden");
  $("#inspector-sub").textContent = "";
  $("#inspector-body").replaceChildren(el("div", { class: "inspector-empty" }, "Loading…"));
  $("#inspector-close").focus();
  try {
    inspectorSnap = await api(`/v1/messages/${encodeURIComponent(userMsgId)}/context`);
    renderInspector(inspectorSnap);
  } catch (e) {
    $("#inspector-body").replaceChildren(el("div", { class: "inspector-empty" }, e.message));
  }
}

function closeInspector() {
  $("#scrim").classList.add("hidden");
  $("#inspector").classList.add("hidden");
  if (inspectorOpener && inspectorOpener.isConnected) inspectorOpener.focus();
  inspectorOpener = null;
}

function stat(value, small, label) {
  return el("div", { class: "stat" }, el("div", { class: "v" }, value, small ? el("small", {}, ` ${small}`) : null), el("div", { class: "k" }, label));
}

function renderInspector(snap) {
  const s = snap.stats;
  $("#inspector-sub").textContent = `${snap.model} · ${timeLabel(snap.created_at)}`;

  const chips = el("div", { class: "chips" }, el("span", { class: "chip accent" }, outcomeLabel(snap)));
  if (snap.fallback) chips.append(el("span", { class: "chip warn" }, "answered by a fallback model"));
  if (s.truncated) chips.append(el("span", { class: "chip warn" }, "your message was shortened to fit"));

  const stats = el(
    "div",
    { class: "stat-grid" },
    stat(formatTokens(s.used_tokens), `of ${formatTokens(s.budget)}`, "Size of this prompt, in tokens, out of the room Crux allows"),
    stat(formatTokens(s.window), "", "The model's total memory for one request (its context window)"),
    stat(formatTokens(s.reserve), "", "Kept free so the model has room to answer"),
    stat(String(s.thread_messages), `of ${s.thread_size}`, "Messages from this thread sent in full"),
    stat(String(s.safety_messages), "", "Latest messages from other threads, added just in case"),
    stat(String(s.facts), "", "Things Crux learned about you and included"),
    stat(String(s.linked_threads), "", "Summaries of related earlier threads"),
    stat(String(s.abbreviated), "", "Older messages squeezed into short notes"),
    stat(s.summary_used ? "Yes" : "No", "", "Summary of the earlier conversation included")
  );

  // The bar is always full: it shows what the prompt is made of. Tiny layers get a minimum width.
  const segs = usageSegments(s);
  const shares = barShares(segs);
  const bar = el("div", { class: "bar", title: "what this prompt is made of" });
  segs.forEach((g, i) => {
    const seg = el("div", { class: `seg ${g.key}`, title: `${g.label}: ${g.tokens} tokens` });
    seg.style.width = shares[i] + "%";
    bar.append(seg);
  });
  const legend = el("div", { class: "legend" }, ...segs.map((g) => el("span", {}, el("i", { class: g.key }), g.label + " ", el("b", {}, `${g.tokens}`), el("span", { class: "muted" }, ` token${g.tokens === 1 ? "" : "s"}`))));
  const roomPct = percent(s.used_tokens, s.budget);
  const usage = el(
    "div",
    { class: "usage" },
    el("p", { class: "usage-line" }, el("b", {}, `${formatTokens(s.used_tokens)} tokens`), ` sent, out of the ${formatTokens(s.budget)} Crux allows for one request (${roomPct < 1 ? "under 1" : Math.round(roomPct)}% used).`),
    bar,
    legend,
    el("p", { class: "note" }, "The bar is always full and shows what the prompt is made of. The wider a color, the more of the prompt it is. Very small parts are drawn a little wider so you can see them.")
  );

  const originTag = (o) => (o ? el("span", { class: `origin ${o}`, title: ORIGINS[o].label }, ORIGINS[o].short) : null);

  const msgNode = (m) =>
    el(
      "div",
      { class: "ctx-msg" + (m.id === snap.message_id ? " latest" : "") },
      el("header", {}, el("span", { class: `role ${m.role}` }, m.role), originTag(messageOrigin(m.role)), m.id === snap.message_id ? el("span", { class: "badge plain" }, "your new message") : null, el("span", { class: "spacer" }), el("span", {}, `${m.tokens} tokens`)),
      el("pre", { class: "raw" }, m.content)
    );

  // Everything that went into the prompt, in the order the model reads it.
  const rows = layerRows(s);
  const layers = rows.map((r, i) => {
    const body = r.messages ? el("div", { class: "layer-msgs" }, ...r.messages.map(msgNode)) : el("pre", { class: "raw" }, r.text);
    return el(
      "details",
      { class: `layer ${r.key}`, open: r.key === "persona" || r.key === "summary" || r.key === "facts" },
      el(
        "summary",
        {},
        el("span", { class: "layer-num" }, String(i + 1)),
        el("span", { class: `dot ${r.key}` }),
        el("span", { class: "layer-title" }, r.title, r.count ? el("span", { class: "tok" }, ` (${r.count})`) : null),
        originTag(r.origin) || (r.messages.some((m) => m.role === "assistant") ? [originTag("you"), originTag("ai")] : originTag("you")),
        el("span", { class: "spacer" }),
        el("span", { class: "tok" }, `${r.tokens} tokens · ${Math.round(percent(r.tokens, s.used_tokens))}% of this prompt`)
      ),
      el("p", { class: "layer-why" }, r.why),
      body
    );
  });
  const raw = el("details", { class: "block" }, el("summary", {}, "Exact system prompt as sent", el("span", { class: "spacer" }), el("span", { class: "tok" }, `${snap.system.length} characters`)), el("pre", { class: "raw" }, snap.system));
  const key = el("div", { class: "origin-key" }, ...["you", "ai", "rules"].map((o) => el("span", {}, originTag(o), " " + ORIGINS[o].label)));

  $("#inspector-body").replaceChildren(
    el(
      "details",
      { class: "explainer", open: true },
      el("summary", {}, "What am I looking at?"),
      el("p", {}, "An AI model has no memory of its own: it only knows what is sent with each request. So for every message, Crux builds a fresh ", el("b", {}, "prompt"), " from three things: who the agent is (its personality), what it should remember (facts about you, summaries of earlier chat), and the latest messages. This panel shows exactly that prompt, plus how much of the model's limited space it used."),
      el("p", {}, "A ", el("b", {}, "token"), " is the unit models read in: about ¾ of a word. The ", el("b", {}, "context window"), " is how many tokens fit in one request. When a chat gets long, Crux summarises older parts so the important bits still fit.")
    ),
    el("section", {}, chips),
    el("section", {}, el("h4", {}, "At a glance"), stats),
    el("section", {}, el("h4", {}, "What the prompt is made of"), usage),
    el("section", {}, el("h4", {}, "How this prompt was built, in the order the model reads it"), el("p", { class: "note first" }, "Together these layers are everything the model saw. The tags show who wrote each one."), key, ...layers),
    el("section", {}, el("h4", {}, "Raw"), raw),
    el("p", { class: "note" }, "Token counts are estimates (about 4 characters per token for every model). The model's own count can differ a little, which is why Crux only fills 85% of the space.")
  );
}

async function copyInspector(button, text) {
  try {
    await navigator.clipboard.writeText(text);
    const was = button.textContent;
    button.textContent = "Copied";
    setTimeout(() => (button.textContent = was), 1200);
  } catch {
    showBanner("Could not copy. Select the text in the panel instead.");
  }
}

let frame = 0;
function scheduleRender() {
  if (frame) return;
  frame = requestAnimationFrame(() => {
    frame = 0;
    renderMessages();
  });
}

// --- sending ---

async function send(text) {
  text = text.trim();
  if (!text || state.sending || !state.selected) return;
  const target = sendTarget(text, state.selected);
  state.sending = true;
  $("#send").disabled = true;
  // A mention of an agent that does not exist must still show its error here, in the current view.
  const lead = leadingAgent(text);
  state.pending = { agent: lead && agentByName(lead) ? lead : state.selected, userId: null, user: text, reply: "", notice: null, model: null, fallback: false, done: false, error: null, queued: 0, delegations: [] };
  renderMessages();

  let routed = state.pending.agent;
  try {
    await askStream(text, target, async (kind, ev) => {
      const p = state.pending;
      if (!p) return;
      if (kind === "queued") p.queued = ev.ahead;
      else if (kind === "delegate") p.delegations.push({ agent: ev.agent, text: ev.text });
      else if (kind === "meta") {
        p.queued = 0;
        p.userId = ev.message_id;
        p.agent = routed = ev.agent;
        if (ev.agent !== state.selected) {
          state.selected = ev.agent; // a leading @agent: moved the conversation to that agent
          renderAgents();
          renderChatTitle();
          if (!state.history[ev.agent]) state.history[ev.agent] = [];
        }
      } else if (kind === "token") p.reply += ev.token;
      else if (kind === "notice") p.notice = ev.text;
      else if (kind === "done") {
        p.model = ev.model;
        p.fallback = !!ev.fallback;
        p.done = true;
      }
      scheduleRender();
    });
    state.pending && (state.pending.done = true);
  } catch (e) {
    if (state.pending) state.pending.error = e.message;
  } finally {
    state.sending = false;
    $("#send").disabled = false;
    const keepNotice = state.pending && (state.pending.error || state.pending.notice);
    if (agentByName(routed)) await loadHistory(routed);
    if (keepNotice && state.pending.userId === null) {
      // nothing was stored (for example an unknown agent): leave the error visible
    } else {
      state.pending = null;
    }
    renderMessages();
    loadAgents(); // an agent's state can change after a turn (for example, a fallback was used)
    $("#input").focus();
  }
}

// --- composer ---

function updateHint() {
  const text = $("#input").value;
  const lead = leadingAgent(text);
  const hint = $("#route-hint");
  if (lead) {
    hint.textContent = agentByName(lead) ? `Will be sent to ${lead}` : `No agent named “${lead}”`;
  } else if (state.selected) {
    hint.textContent = `Sending to ${state.selected}`;
  } else {
    hint.textContent = "";
  }
}

function autosize() {
  const t = $("#input");
  t.style.height = "auto";
  t.style.height = Math.min(t.scrollHeight, 180) + "px";
  t.style.overflowY = t.scrollHeight > 180 ? "auto" : "hidden"; // no scrollbar until the box stops growing
}

function closeMenu() {
  state.menu = { items: [], index: 0, mention: null };
  $("#mention-menu").classList.add("hidden");
}

function updateMenu() {
  const t = $("#input");
  const mention = mentionAt(t.value, t.selectionStart);
  if (!mention) return closeMenu();
  const items = filterAgents(state.agents, mention.query).slice(0, 6);
  if (!items.length) return closeMenu();
  state.menu = { items, index: Math.min(state.menu.index, items.length - 1), mention };
  const menu = $("#mention-menu");
  menu.replaceChildren(
    ...items.map((a, i) =>
      el(
        "button",
        {
          type: "button",
          class: "mention-item" + (i === state.menu.index ? " active" : ""),
          role: "option",
          onmousedown: (e) => {
            e.preventDefault();
            acceptMention(i);
          },
        },
        `@agent:${a.name}`
      )
    )
  );
  menu.classList.remove("hidden");
}

function acceptMention(i) {
  const t = $("#input");
  const { items, mention } = state.menu;
  const r = applyMention(t.value, t.selectionStart, mention, items[i].name);
  t.value = r.text;
  t.setSelectionRange(r.cursor, r.cursor);
  closeMenu();
  updateHint();
  autosize();
}

function wireComposer() {
  const t = $("#input");
  t.addEventListener("input", () => {
    updateHint();
    autosize();
    updateMenu();
  });
  t.addEventListener("click", updateMenu);
  t.addEventListener("blur", () => setTimeout(closeMenu, 100));
  t.addEventListener("keydown", (e) => {
    const open = !$("#mention-menu").classList.contains("hidden");
    if (open) {
      const n = state.menu.items.length;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        state.menu.index = (state.menu.index + (e.key === "ArrowDown" ? 1 : n - 1)) % n;
        return updateMenu();
      }
      if (e.key === "Tab" || e.key === "Enter") {
        e.preventDefault();
        return acceptMention(state.menu.index);
      }
      if (e.key === "Escape") return closeMenu();
    }
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      $("#composer").requestSubmit();
    }
  });
  $("#composer").addEventListener("submit", (e) => {
    e.preventDefault();
    const text = t.value;
    if (!text.trim() || state.sending) return;
    t.value = "";
    autosize();
    updateHint();
    closeMenu();
    send(text);
  });
}

// --- shared bits for the Setup and Agents tabs ---

function row(...cells) {
  return el("tr", {}, ...cells.map((c) => el("td", {}, c)));
}

function head(...cells) {
  return el("tr", {}, ...cells.map((c) => el("th", {}, c)));
}

function healthBadge(health, why) {
  return el("span", { class: "badge " + (health === "healthy" ? "ok" : "bad"), title: why || "" }, health === "healthy" ? "working" : "not reachable");
}

// Everything the Setup and Agents tabs show, loaded from the API by refreshAll().
const setup = { agents: [], providers: [], models: [], emb: null, catalog: null, installed: [], installedFor: null, installedError: null, lastAdded: null, provider: null };

const realProviders = () => setup.providers.filter((p) => p.type !== "stub");
const realModels = () => setup.models.filter((m) => !m.id.startsWith("stub/"));
const isTestModel = (id) => id.startsWith("stub/");
// "stub/down" exists to rehearse an outage: it always fails. Everything else under stub/ just echoes.
const testLabel = (id) => (id === "stub/down" ? "test model that always fails" : "built-in test model");

async function refreshAll() {
  try {
    const [agents, providers, models, emb] = await Promise.all([api("/v1/agents"), api("/v1/providers"), api("/v1/models"), api("/v1/embeddings")]);
    Object.assign(setup, { agents, providers, models, emb });
    if (!setup.catalog) setup.catalog = await api("/v1/catalog");
  } catch (e) {
    showBanner(e.message);
    return;
  }
  fillProviderSelects();
  const provider = $("#model-provider").value;
  if (provider && setup.installedFor !== provider) await loadInstalled(provider);
  renderSteps();
  renderProviderCards();
  renderStep2();
  renderStep3();
  renderModelsTable();
  renderEmbeddings();
  renderAgentsTable();
  fillAgentForm(setup.models);
  renderAllowList();
  runs.providers = setup.providers;
}

// fillSelect rebuilds a <select>'s options only when they changed, keeping what the user picked.
function fillSelect(select, values, labelOf = (v) => v) {
  if (values.join("\n") === [...select.options].map((o) => o.value).join("\n")) return;
  const keep = select.value;
  select.replaceChildren(...values.map((v) => el("option", { value: v }, labelOf(v))));
  if (values.includes(keep)) select.value = keep;
}

function fillProviderSelects() {
  const names = realProviders().map((p) => p.name);
  fillSelect($("#model-provider"), names);
  fillSelect($("#embedding-provider"), names);
}

// --- the three steps ---

function renderSteps() {
  const done = [realProviders().length > 0, realModels().length > 0, setup.agents.some((a) => !isTestModel(a.model))];
  const current = done.indexOf(false);
  const titles = ["Connect an AI", "Get a model", "Give it to an agent"];
  setKids(
    $("#steps"),
    ...titles.map((t, i) =>
      el(
        "li",
        { class: (done[i] ? "done " : "") + (i === current ? "current" : "") },
        el("a", { href: "#", onclick: (e) => (e.preventDefault(), $(`#step-${i + 1}`).scrollIntoView({ behavior: "smooth", block: "start" })) }, el("span", { class: "dotnum" }, done[i] ? "✓" : String(i + 1)), t)
      )
    ),
    current === -1 ? el("li", { class: "all-done" }, "All set! ", el("a", { href: "#", "data-goto": "chat" }, "Start chatting →")) : null
  );
  for (let i = 0; i < 3; i++) $(`#step-${i + 1}`).classList.toggle("is-done", done[i]);
}

// Once an AI service is connected, hide its sign-up controls (direct children only) and keep the status.
function showOnly(option, connected) {
  for (const n of option.querySelectorAll(":scope > input, :scope > details, :scope > .option-actions, :scope > .tiny")) n.classList.toggle("hidden", connected);
}

function renderProviderCards() {
  const cards = [
    { type: "ollama", state: "#ollama-state", option: "#opt-ollama", name: "Ollama", fix: "Is the Ollama app running? Open it, then press Recheck." },
    { type: "anthropic", state: "#claude-state", option: "#opt-claude", name: "Claude", fix: "Check your internet connection and API key, then press Recheck." },
  ];
  for (const c of cards) {
    const p = setup.providers.find((x) => x.type === c.type);
    showOnly($(c.option), !!p);
    $(c.option).classList.toggle("connected", !!p);
    const box = $(c.state);
    if (!p) {
      box.replaceChildren();
      continue;
    }
    const n = setup.models.filter((m) => m.provider === p.name).length;
    setKids(
      box,
      el("div", { class: "connected-line" }, el("strong", {}, `✓ Connected`), healthBadge(p.health, p.error), el("span", { class: "muted" }, `${n} model${n === 1 ? "" : "s"} added`)),
      p.health === "healthy" ? null : el("p", { class: "warn-text" }, `Crux can't reach ${c.name} right now. ${c.fix}${p.error ? ` (${p.error})` : ""}`),
      el("div", { class: "option-actions" }, el("button", { class: "ghost-btn", type: "button", onclick: () => recheckProvider(p) }, "Recheck"), el("button", { class: "link-btn danger", type: "button", onclick: () => removeProvider(p) }, "Disconnect"))
    );
  }
}

async function connectOllama() {
  const endpoint = $("#ollama-endpoint").value.trim();
  try {
    const p = await api("/v1/providers", { method: "POST", body: { type: "ollama", endpoint } });
    hideBanner();
    if (p.health !== "healthy") showBanner(`Ollama is connected, but Crux can't reach it at ${p.endpoint}. Install it from ollama.com and make sure the app is running, then press Recheck.`);
    $("#ollama-endpoint").value = "";
    await refreshAll();
  } catch (e) {
    showBanner(e.message);
  }
}

async function connectClaude() {
  const key = $("#claude-key").value.trim();
  if (!key) return showBanner("Paste your Anthropic API key first.");
  try {
    await api("/v1/providers", { method: "POST", body: { type: "anthropic", api_key: key } });
    $("#claude-key").value = "";
    hideBanner();
    await refreshAll();
  } catch (e) {
    showBanner(e.message);
  }
}

async function recheckProvider(p) {
  try {
    const v = await api("/v1/provider-tests", { method: "POST", body: { id: p.name } });
    if (v.health === "healthy") hideBanner();
    else showBanner(`Still not reachable: ${v.error || "no answer"}`);
    await refreshAll();
  } catch (e) {
    showBanner(e.message);
  }
}

async function removeProvider(p) {
  const mine = setup.models.filter((m) => m.provider === p.name);
  const lines = [`Disconnect ${p.name}?`];
  if (mine.length) lines.push(`\nIts ${mine.length} model${mine.length === 1 ? "" : "s"} will be removed from Crux (they stay installed on the provider). Agents using them will stop answering until you pick another model.`);
  if (p.type === "anthropic") lines.push("\nYour stored API key is deleted.");
  if (!confirm(lines.join("\n"))) return;
  try {
    for (const m of mine) await api("/v1/models/" + m.id, { method: "DELETE" });
    await api("/v1/providers/" + encodeURIComponent(p.name), { method: "DELETE" });
    hideBanner();
    setup.installedFor = null;
    await refreshAll();
    loadAgents();
  } catch (e) {
    showBanner(e.message);
  }
}

// --- step 2: get a model ---

let installing = false;

function setBusy(busy) {
  for (const b of document.querySelectorAll("#step-2 button, #embedding-form button")) b.disabled = busy;
}

// installModel installs a model through its provider; the daemon streams download progress as SSE.
// It reports into the element `out` and returns true on success.
async function installModel(provider, name, out) {
  if (installing) {
    showBanner("Another download is still running. Wait for it to finish.");
    return false;
  }
  installing = true;
  setBusy(true);
  out.textContent = "Starting…";
  try {
    let id = null;
    await streamPost("/v1/models", { provider, name }, (kind, data) => {
      if (kind === "progress") out.textContent = `${name}: ${progressText(data)}`;
      if (kind === "done") id = data.id;
    });
    out.textContent = `✓ Added ${id}. Next: give it to an agent in step 3.`;
    setup.lastAdded = id;
    setup.installedFor = null;
    hideBanner();
    return true;
  } catch (err) {
    out.textContent = "";
    showBanner(err.message);
    return false;
  } finally {
    installing = false;
    setBusy(false);
  }
}

function progressText(p) {
  const pct = p.total ? ` ${Math.floor((p.completed / p.total) * 100)}%` : "";
  return `${p.status || "working"}${pct}`;
}

function formatSize(gb) {
  return gb < 1 ? `${Math.round(gb * 1000)} MB` : `${gb.toFixed(1)} GB`;
}

function bytesLabel(b) {
  return b ? formatSize(b / 1e9) : "";
}

const FIT = {
  good: { label: "Yes, comfortably", level: "ok" },
  tight: { label: "Yes, but may be slow", level: "warn" },
  too_big: { label: "Probably not", level: "bad" },
  unknown: { label: "Unknown", level: "plain" },
};

function selectedProvider() {
  return setup.providers.find((p) => p.name === $("#model-provider").value) || null;
}

const CLAUDE_PICKS = [
  ["claude-sonnet-5-5", "Sonnet 5.5", "Balanced: smart and fairly fast. A good default."],
  ["claude-opus-5-5", "Opus 5.5", "Most capable, slower, costs more."],
  ["claude-haiku-5-5", "Haiku 5.5", "Fastest and cheapest, good for simple tasks."],
];

function renderStep2() {
  const real = realProviders();
  $("#step2-empty").classList.toggle("hidden", real.length > 0);
  $("#step2-body").classList.toggle("hidden", real.length === 0);
  if (!real.length) return;
  const p = selectedProvider();
  const isOllama = p && p.type === "ollama";
  $("#browse-ollama").classList.toggle("hidden", !isOllama);
  $("#browse-claude").classList.toggle("hidden", !p || p.type !== "anthropic");
  if (!p) return;
  $("#model-provider").parentElement.classList.toggle("hidden", real.length < 2); // nothing to choose with one service
  const have = new Set(setup.models.map((m) => m.id));
  if (p.type === "anthropic") {
    $("#claude-picks").replaceChildren(
      ...CLAUDE_PICKS.map(([id, label, note]) =>
        have.has(`${p.name}/${id}`)
          ? el("span", { class: "pick added" }, el("strong", {}, label), el("span", {}, "✓ Added"))
          : el("button", { class: "pick", type: "button", onclick: () => addModelByName(p.name, id) }, el("strong", {}, label), el("span", {}, note), el("em", {}, id))
      )
    );
    $("#model-name").placeholder = "…or type another model name your account can use";
  } else if (isOllama) {
    $("#model-name").placeholder = "…or type any Ollama model name, for example llama3.2:3b";
    renderBrowse(p);
  }
}

function recommended(models) {
  const good = models.filter((m) => m.kind === "chat" && !m.vision && m.fit === "good");
  if (good.length) return good.reduce((a, b) => (b.size_gb > a.size_gb ? b : a)).model;
  return models.some((m) => m.fit === "unknown") ? "llama3.2:3b" : null;
}

function renderBrowse(p) {
  const cat = setup.catalog;
  $("#browse-note").textContent = cat.ram_gb
    ? `Your computer has about ${cat.ram_gb.toFixed(0)} GB of memory (RAM). We checked which models should run well on it. The list is a hand-picked starting point; you can add any Ollama model by name below.`
    : "We could not detect how much memory your computer has. The list is a hand-picked starting point; you can add any Ollama model by name below.";
  const have = new Set(setup.models.map((m) => m.id));
  const embeddingId = setup.emb && setup.emb.configured ? `${setup.emb.provider}/${setup.emb.model}` : null;
  const kind = $("#browse-kind").value;
  const q = $("#browse-filter").value.trim().toLowerCase();
  const onlyFit = $("#browse-fit").checked;
  const best = recommended(cat.models);
  let rows = cat.models.filter((m) => {
    if (kind === "vision" ? !m.vision : kind === "chat" ? m.kind !== "chat" || m.vision : kind && m.kind !== kind) return false;
    if (onlyFit && m.fit === "too_big") return false;
    return !q || m.model.toLowerCase().includes(q) || m.note.toLowerCase().includes(q);
  });
  rows = [...rows.filter((m) => m.model === best), ...rows.filter((m) => m.model !== best)];
  $("#browse-table").replaceChildren(
    head("Model", "What it is", "Download", "Runs on your computer?", ""),
    ...(rows.length
      ? rows.map((m) => {
          const fit = FIT[m.fit] || FIT.unknown;
          const id = `${p.name}/${m.model}`;
          let action;
          if (m.kind === "embedding") action = embeddingId === id ? el("span", { class: "muted" }, "✓ In use") : el("button", { class: "ghost-btn", type: "button", onclick: () => useEmbedding(p.name, m) }, "Use for memory search");
          else if (have.has(id)) action = el("span", { class: "muted" }, "✓ Added");
          else action = el("button", { class: "ghost-btn", type: "button", onclick: () => addFromCatalog(p.name, m) }, "Download");
          return row(el("span", {}, el("strong", {}, m.model), m.model === best ? el("span", { class: "badge ok" }, "Recommended") : null), m.note + (m.vision ? " (can look at images)" : ""), formatSize(m.size_gb), el("span", { class: `badge ${fit.level} nomargin` }, fit.label), action);
        })
      : [row("Nothing matches. Clear the search, or untick “Hide models too big for this computer”.")])
  );
  $("#model-suggestions").replaceChildren(...cat.models.filter((m) => m.kind === "chat").map((m) => el("option", { value: m.model }, m.note)));

  const list = setup.installed;
  $("#browse-installed").replaceChildren(
    head("Model", "Size", ""),
    ...(setup.installedError
      ? [row(setup.installedError)]
      : list.length
        ? list.map((m) => {
            const id = `${p.name}/${m.name}`;
            const isEmb = cat.models.some((c) => c.kind === "embedding" && (c.model === m.name || `${c.model}:latest` === m.name));
            return row(m.name, bytesLabel(m.size_bytes), have.has(id) ? el("span", { class: "muted" }, "✓ Added") : isEmb ? el("span", { class: "muted" }, "memory-search model: use it in the list above") : el("button", { class: "ghost-btn", type: "button", onclick: () => addModelByName(p.name, m.name) }, "Register"));
          })
        : [row("Nothing downloaded in Ollama yet.")])
  );
}

async function loadInstalled(name) {
  setup.installedFor = name;
  setup.installedError = null;
  const p = setup.providers.find((x) => x.name === name);
  if (!p || p.type !== "ollama") {
    setup.installed = [];
    return;
  }
  try {
    setup.installed = await api(`/v1/providers/${encodeURIComponent(name)}/installed`);
  } catch (e) {
    setup.installed = [];
    setup.installedError = e.message;
  }
}

async function addModelByName(provider, name) {
  if (await installModel(provider, name, $("#browse-progress"))) await refreshAll();
}

async function addFromCatalog(provider, m) {
  if (m.fit === "too_big" && !confirm(`${m.model} is about ${formatSize(m.size_gb)} and probably too big for this computer. Download it anyway?`)) return;
  await addModelByName(provider, m.model);
}

async function useEmbedding(provider, m) {
  const current = setup.emb && setup.emb.configured ? `${setup.emb.provider}/${setup.emb.model}` : null;
  const warn = current
    ? `Switch memory search from ${current} to ${provider}/${m.model}?\n\nNotes made with different helper models can't be compared, so older threads and facts may be matched less well for a while.`
    : `Use ${provider}/${m.model} for memory search?`;
  if (!confirm(warn)) return;
  if (await runEmbeddingSetup(provider, m.model, $("#browse-progress"))) await refreshAll();
}

// --- step 3: give the model to an agent ---

function renderStep3() {
  const models = realModels();
  $("#step3-empty").classList.toggle("hidden", models.length > 0);
  $("#use-form").classList.toggle("hidden", models.length === 0);
  if (!models.length) return;
  fillSelect($("#use-agent"), setup.agents.map((a) => a.name));
  fillSelect($("#use-model"), models.map((m) => m.id));
  if (setup.lastAdded && models.some((m) => m.id === setup.lastAdded)) {
    $("#use-model").value = setup.lastAdded;
    setup.lastAdded = null;
  }
}

async function useModel(e) {
  e.preventDefault();
  const agent = $("#use-agent").value;
  const model = $("#use-model").value;
  try {
    await api("/v1/agents/" + encodeURIComponent(agent), { method: "PATCH", body: { model } });
    hideBanner();
    const done = $("#use-done");
    done.replaceChildren(`✓ ${agent} now answers with ${model}. `, el("button", { class: "link-btn", type: "button", "data-goto": "chat" }, "Go to Chat →"));
    done.classList.remove("hidden");
    await refreshAll();
    loadAgents();
  } catch (err) {
    showBanner(err.message);
  }
}

// --- your models ---

async function testModel(m) {
  try {
    const r = await api("/v1/model-tests", { method: "POST", body: { id: m.id } });
    if (r.ok) {
      hideBanner();
      alert(`${m.id} answered. It works.`);
    } else showBanner(`${m.id} did not answer: ${r.error}`);
  } catch (err) {
    showBanner(err.message);
  }
}

async function removeModel(m) {
  try {
    const d = await api("/v1/models/" + m.id);
    const bound = (d.agents || []).map((a) => `  ${a.name}: ${a.outcome}`).join("\n");
    const impact = bound ? `\n\nAgents using it:\n${bound}` : "";
    if (!confirm(`Remove model “${m.id}” from Crux?${impact}`)) return;
    const purge = !isTestModel(m.id) && confirm("Also delete the model's files from the provider, to free disk space?\n\nOK = delete the files too\nCancel = only remove it from Crux (the files stay)");
    await api("/v1/models/" + m.id + (purge ? "?purge=true" : ""), { method: "DELETE" });
    hideBanner();
    setup.installedFor = null;
    await refreshAll();
    loadAgents();
  } catch (err) {
    showBanner(err.message);
  }
}

function renderModelsTable() {
  const models = setup.models;
  const rows = models.map((m) =>
    row(
      el("span", {}, el("strong", {}, m.id), isTestModel(m.id) ? el("span", { class: "badge plain" }, testLabel(m.id)) : null),
      `${formatTokens(m.context_window)} tokens (about ${formatTokens(Math.round(m.context_window * 0.75))} words)`,
      m.vision ? "yes" : "no",
      healthBadge(m.health),
      el("span", {}, el("button", { class: "link-btn", type: "button", onclick: () => testModel(m) }, "Test"), isTestModel(m.id) ? null : el("button", { class: "link-btn danger", type: "button", onclick: () => removeModel(m) }, "Remove"))
    )
  );
  $("#models-table").replaceChildren(head("Model", "Remembers", "Understands images", "Status", ""), ...(realModels().length ? [] : [row("No real models yet. Add one in step 2.", "", "", "", "")]), ...rows);
}

// --- memory search (embeddings) ---

function renderEmbeddings() {
  const emb = setup.emb;
  const box = $("#status-embeddings");
  if (!emb.configured) setKids(box, el("p", { class: "muted" }, "Not set up yet."));
  else
    setKids(
      box,
      el("p", {}, `Using ${emb.provider}/${emb.model} `, el("span", { class: "badge " + (emb.healthy ? "ok" : "bad") }, emb.healthy ? "working" : "not working")),
      emb.builtin ? el("p", { class: "muted" }, "This is the built-in basic helper: it only matches words that appear in both texts, so related threads are often missed. Set up a real one below (needs Ollama).") : null,
      emb.error ? el("p", { class: "warn-text" }, emb.error) : null
    );
  const none = realProviders().length === 0;
  $("#embedding-form button").disabled = none || installing;
  if (none) $("#embedding-progress").textContent = "Connect Ollama in step 1 first.";
}

// runEmbeddingSetup installs the memory-search model and makes it the one Crux uses.
async function runEmbeddingSetup(provider, model, out) {
  if (installing) {
    showBanner("Another download is still running. Wait for it to finish.");
    return false;
  }
  installing = true;
  setBusy(true);
  out.textContent = "Starting…";
  try {
    await streamPost("/v1/embeddings", { provider, model }, (kind, data) => {
      if (kind === "progress") out.textContent = `${model}: ${progressText(data)}`;
      if (kind === "done") out.textContent = `✓ Memory search now uses ${data.provider}/${data.model}.`;
    });
    hideBanner();
    return true;
  } catch (err) {
    out.textContent = "";
    showBanner(err.message);
    return false;
  } finally {
    installing = false;
    setBusy(false);
  }
}

async function setupEmbeddings(e) {
  e.preventDefault();
  const provider = $("#embedding-provider").value;
  const model = $("#embedding-model").value.trim();
  if (!provider || !model) return showBanner("Connect Ollama first (step 1), then choose the memory-search model.");
  if (await runEmbeddingSetup(provider, model, $("#embedding-progress"))) await refreshAll();
}

// --- agents tab: create, edit, delete ---

let editingAgent = null; // name of the agent being edited, or null when creating

function renderAgentsTable() {
  $("#agents-table").replaceChildren(
    head("Agent", "Status", "Model", "Backups", "Can ask other agents", ""),
    ...setup.agents.map((a) => {
      const info = stateInfo(a.state);
      return row(
        el("span", {}, el("strong", {}, a.name), a.is_default ? el("span", { class: "badge plain" }, "default") : null),
        el("span", { class: `badge ${info.level} nomargin` }, info.label),
        el("span", {}, a.model, isTestModel(a.model) ? el("span", { class: "badge plain" }, testLabel(a.model)) : null),
        (a.fallbacks || []).map((f) => f.model + (f.allow_remote ? " (cloud allowed)" : "")).join(", ") || "none",
        delegationText(a),
        el(
          "span",
          {},
          el("button", { class: "link-btn", type: "button", onclick: () => (selectAgent(a.name), showTab("chat")) }, "Chat"),
          el("button", { class: "link-btn", type: "button", onclick: () => editAgent(a) }, "Edit"),
          a.is_default ? null : el("button", { class: "link-btn danger", type: "button", onclick: () => removeAgent(a) }, "Delete")
        )
      );
    })
  );
}

// fillAgentForm keeps the model choices current without losing what is being typed or ticked.
function fillAgentForm(models) {
  const ids = models.map((m) => m.id);
  const select = $("#agent-model");
  if (ids.join() === [...select.options].map((o) => o.value).join()) return;
  const keep = select.value;
  const ticked = new Map([...document.querySelectorAll("#agent-fallbacks .fb-row")].map((r) => [r.dataset.model, { on: r.querySelector(".fb").checked, remote: r.querySelector(".fb-remote").checked }]));
  select.replaceChildren(...ids.map((id) => el("option", { value: id }, isTestModel(id) ? `${id} (${testLabel(id)})` : id)));
  // A new agent should start on a real model if there is one, otherwise on the harmless echo model.
  const preferred = ids.find((id) => !isTestModel(id)) || ids.find((id) => id === "stub/echo");
  select.value = ids.includes(keep) ? keep : preferred || select.value;
  $("#agent-fallbacks").replaceChildren(
    el("legend", {}, "Backup models (tried in order if the main model does not answer)"),
    ...(ids.length ? ids.map((id) => fallbackRow(id, ticked.get(id))) : [el("span", { class: "muted" }, "Add a model first.")])
  );
}

function fallbackRow(id, was) {
  const fb = el("input", { type: "checkbox", class: "fb" });
  const remote = el("input", { type: "checkbox", class: "fb-remote" });
  fb.checked = !!(was && was.on);
  remote.checked = !!(was && was.remote);
  return el("div", { class: "fb-row", "data-model": id }, el("label", {}, fb, " ", id), el("label", { class: "remote", title: "Cloud models send your messages to another company. They are only used as a backup if you tick this." }, remote, " allow if it runs in the cloud"));
}

function chosenFallbacks() {
  return [...document.querySelectorAll("#agent-fallbacks .fb-row")]
    .filter((r) => r.querySelector(".fb").checked)
    .map((r) => ({ model: r.dataset.model, allow_remote: r.querySelector(".fb-remote").checked }));
}

function resetAgentForm() {
  editingAgent = null;
  const model = $("#agent-model").value;
  $("#agent-form").reset();
  if (model) $("#agent-model").value = model;
  $("#agent-name").disabled = false;
  $("#agent-delegate").checked = false;
  renderAllowList([]);
  $("#agent-form-title").textContent = "Create an agent";
  $("#agent-submit").textContent = "Create agent";
  $("#agent-cancel").classList.add("hidden");
  for (const r of document.querySelectorAll("#agent-fallbacks .fb-row")) {
    r.querySelector(".fb").checked = false;
    r.querySelector(".fb-remote").checked = false;
  }
}

function editAgent(a) {
  resetAgentForm();
  editingAgent = a.name;
  $("#agent-form-title").textContent = `Edit ${a.name}`;
  $("#agent-submit").textContent = "Save changes";
  $("#agent-cancel").classList.remove("hidden");
  $("#agent-name").value = a.name;
  $("#agent-name").disabled = true;
  $("#agent-persona").value = a.persona || "";
  $("#agent-model").value = a.model;
  $("#agent-outage").value = a.on_outage;
  $("#agent-removal").value = a.on_removal;
  const d = a.delegation || {};
  $("#agent-delegate").checked = !!d.enabled;
  renderAllowList((d.allow || []).map((id) => (setup.agents.find((x) => x.id === id) || {}).name).filter(Boolean));
  const adv = $("#agent-form .advanced");
  adv.open = (a.fallbacks || []).length > 0 || a.on_outage !== "retry" || a.on_removal !== "fail";
  for (const f of a.fallbacks || []) {
    const row = [...document.querySelectorAll("#agent-fallbacks .fb-row")].find((r) => r.dataset.model === f.model);
    if (!row) continue;
    row.querySelector(".fb").checked = true;
    row.querySelector(".fb-remote").checked = !!f.allow_remote;
  }
  $("#agent-form").scrollIntoView({ block: "center" });
}

async function saveAgent(e) {
  e.preventDefault();
  const body = {
    persona: $("#agent-persona").value.trim(),
    model: $("#agent-model").value,
    fallbacks: chosenFallbacks(),
    on_outage: $("#agent-outage").value,
    on_removal: $("#agent-removal").value,
    delegation: delegationFor(),
  };
  try {
    const v = editingAgent
      ? await api("/v1/agents/" + encodeURIComponent(editingAgent), { method: "PATCH", body })
      : await api("/v1/agents", { method: "POST", body: { ...body, name: $("#agent-name").value.trim() } });
    hideBanner();
    resetAgentForm();
    $("#agent-warn").textContent = (v.warnings || []).join(" ");
    await refreshAll();
    loadAgents();
  } catch (err) {
    showBanner(err.message);
  }
}

async function removeAgent(a) {
  if (!confirm(`Delete agent “${a.name}”?\n\nIts conversations and everything it learned about you are deleted with it. This cannot be undone.`)) return;
  try {
    await api("/v1/agents/" + encodeURIComponent(a.name), { method: "DELETE" });
    hideBanner();
    if (editingAgent === a.name) resetAgentForm();
    delete state.history[a.name];
    await refreshAll();
    loadAgents();
  } catch (err) {
    showBanner(err.message);
  }
}

// --- memory tab ---

async function renderMemory() {
  const select = $("#memory-agent");
  if (select.options.length !== state.agents.length) {
    select.replaceChildren(...state.agents.map((a) => el("option", { value: a.name }, a.name)));
    select.value = state.selected || (state.agents[0] && state.agents[0].name) || "";
  }
  await loadFacts();
}

async function loadFacts() {
  const agent = $("#memory-agent").value;
  const list = $("#memory-list");
  try {
    const facts = await api("/v1/knowledge?agent=" + encodeURIComponent(agent));
    if (!facts.length) {
      list.replaceChildren(el("li", { class: "muted" }, "Nothing learned yet."));
      return;
    }
    list.replaceChildren(
      ...facts.map((f) =>
        el(
          "li",
          { class: "fact" },
          el("span", { class: "text" }, f.content),
          el("span", { class: "badge plain" }, f.source),
          el("button", { class: "link-btn", type: "button", onclick: () => editFact(f) }, "Edit"),
          el("button", { class: "link-btn danger", type: "button", onclick: () => deleteFact(f) }, "Forget")
        )
      )
    );
  } catch (e) {
    showBanner(e.message);
  }
}

async function editFact(f) {
  const next = prompt("Change this fact:", f.content);
  if (next === null || !next.trim() || next.trim() === f.content) return;
  try {
    await api("/v1/knowledge/" + encodeURIComponent(f.id), { method: "PATCH", body: { content: next } });
    await loadFacts();
  } catch (e) {
    showBanner(e.message);
  }
}

async function deleteFact(f) {
  if (!confirm(`Forget “${f.content}”?`)) return;
  try {
    await api("/v1/knowledge/" + encodeURIComponent(f.id), { method: "DELETE" });
    await loadFacts();
  } catch (e) {
    showBanner(e.message);
  }
}

// --- runs: what the agents are doing (live) ---

const runs = { list: [], dismissed: new Set(), providers: [] };

const FINISHED_VISIBLE_MS = 15 * 60 * 1000; // finished runs stay on the graph for a while

// agentRuns are an agent's runs that have not finished.
const agentRuns = (name) => runs.list.filter((r) => r.agent === name && isActiveRun(r));

function applyRun(r) {
  runs.list = mergeRun(runs.list, r);
  if (runs.list.length > 300) runs.list.length = 300;
  onRunsChanged(r);
}

let historyTimer = 0;
// A run for the agent being viewed changed, so its chat may have a new task or reply in it.
function refreshViewedChat(r) {
  if (!r || r.agent !== state.selected || state.pending) return;
  clearTimeout(historyTimer);
  historyTimer = setTimeout(async () => {
    if (state.pending) return;
    await loadHistory(state.selected);
    if (state.tab === "chat" && !state.pending) renderMessages();
  }, 250);
}

function onRunsChanged(changed) {
  const active = runs.list.filter(isActiveRun);
  const badge = $("#activity-count");
  badge.textContent = String(active.length);
  badge.classList.toggle("hidden", active.length === 0);
  badge.classList.toggle("alert", active.some((r) => r.status === "awaiting_approval"));
  renderAgentTasks();
  renderApproval();
  if (state.tab === "activity") renderActivity();
  refreshViewedChat(changed);
}

// connectEvents keeps a live feed of run changes. It starts with every run still alive, then
// applies each change; if the connection drops it tries again.
async function connectEvents() {
  for (;;) {
    try {
      const resp = await fetch("/v1/events", { headers: authHeaders() });
      if (!resp.ok) throw new Error("events " + resp.status);
      const reader = resp.body.getReader();
      const decoder = new TextDecoder();
      const parser = new SSEParser();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        for (const ev of parser.feed(decoder.decode(value, { stream: true }))) {
          let data;
          try {
            data = JSON.parse(ev.data);
          } catch {
            continue;
          }
          if (ev.event === "snapshot") await loadRuns(data);
          else if (ev.event === "run") applyRun(data);
        }
      }
    } catch {
      /* reconnect below */
    }
    await new Promise((r) => setTimeout(r, 3000));
  }
}

// loadRuns refreshes the list from the daemon (recent runs plus the live ones given).
async function loadRuns(live = []) {
  try {
    const recent = await api("/v1/runs?limit=80");
    let list = [];
    for (const r of [...recent, ...live]) list = mergeRun(list, r);
    runs.list = list;
  } catch {
    for (const r of live) runs.list = mergeRun(runs.list, r);
  }
  onRunsChanged();
}

async function cancelRun(r) {
  try {
    await api(`/v1/runs/${encodeURIComponent(r.id)}/cancel`, { method: "POST" });
  } catch (e) {
    if (!/finished/.test(e.message)) showBanner(e.message);
  }
}

async function decideRun(r, how, remember = false) {
  try {
    await api(`/v1/runs/${encodeURIComponent(r.id)}/${how}`, { method: "POST", body: how === "approve" ? { remember } : undefined });
    runs.dismissed.delete(r.id);
    if (remember) loadAgents();
  } catch (e) {
    showBanner(e.message);
  }
}

const statusBadge = (status) => {
  const info = runStatusInfo(status);
  return el("span", { class: `badge ${info.level} run-${status}` }, info.label);
};

const runWho = (r) => `from ${requesterLabel(r)}`;

// runButtons are the actions that make sense for a run in its current state.
function runButtons(r) {
  if (r.status === "awaiting_approval") {
    return [
      el("button", { class: "link-btn", type: "button", onclick: () => decideRun(r, "approve") }, "Allow"),
      el("button", { class: "link-btn danger", type: "button", onclick: () => decideRun(r, "reject") }, "Don't allow"),
    ];
  }
  if (isActiveRun(r)) return [el("button", { class: "link-btn danger", type: "button", onclick: () => cancelRun(r) }, r.requester === "user" && r.status === "running" ? "Stop" : "Cancel")];
  return [];
}

// --- an agent's own task list, above its chat ---

function renderAgentTasks() {
  const box = $("#agent-tasks");
  const mine = state.selected ? agentRuns(state.selected) : [];
  box.classList.toggle("hidden", mine.length === 0);
  if (mine.length === 0) return box.replaceChildren();
  const order = { running: 0, waiting: 0, awaiting_approval: 1, queued: 2 };
  mine.sort((a, b) => order[a.status] - order[b.status] || (a.created_at < b.created_at ? -1 : 1));
  box.replaceChildren(
    el("div", { class: "tasks-title" }, `${state.selected} is working on ${mine.length === 1 ? "1 task" : mine.length + " tasks"}`, el("span", { class: "muted" }, " · it does one at a time, the rest wait in line")),
    ...mine.map((r) =>
      el(
        "div",
        { class: "task-row" },
        statusBadge(r.status),
        el("span", { class: "task-text" }, r.task || "(no description)"),
        el("span", { class: "muted tiny" }, `${runWho(r)} · ${runAge(r.created_at)}`),
        el("span", { class: "task-actions" }, ...runButtons(r))
      )
    )
  );
}

// --- approval popup: an agent wants to hand a task to an agent it may not ask on its own ---

const isRemoteModel = (id) => {
  const p = runs.providers.find((x) => x.name === String(id).split("/")[0]);
  return !!p && p.type === "anthropic";
};

let approvalShown = null;

function renderApproval() {
  const pending = runs.list.filter((r) => r.status === "awaiting_approval").sort((a, b) => (a.created_at < b.created_at ? -1 : 1));
  const open = pending.filter((r) => !runs.dismissed.has(r.id));
  const r = open[0];
  const box = $("#approval");
  const show = !!r;
  box.classList.toggle("hidden", !show);
  $("#approval-scrim").classList.toggle("hidden", !show);
  if (!r) {
    approvalShown = null;
    return;
  }
  const target = agentByName(r.agent);
  const where = target ? (isRemoteModel(target.model) ? `${r.agent} runs in the cloud (${target.model}), so this task would be sent to another company.` : `${r.agent} runs on your computer (${target.model}).`) : "";
  const caller = r.requester_name || "An agent";
  $("#approval-who").replaceChildren(el("strong", {}, `Agent ${caller}`), ` wants to hand a task to `, el("strong", {}, `agent ${r.agent}`), ". It is not on its list of agents it may ask on its own.");
  $("#approval-task").textContent = r.task || "(no description)";
  $("#approval-where").textContent = where;
  $("#approval-always").textContent = `Always allow ${caller} to ask ${r.agent}`;
  $("#approval-more").textContent = open.length > 1 ? `${open.length - 1} more waiting after this one.` : "";
  if (approvalShown !== r.id) {
    approvalShown = r.id;
    $("#approval-approve").focus();
  }
}

function firstApproval() {
  return runs.list.filter((r) => r.status === "awaiting_approval" && !runs.dismissed.has(r.id)).sort((a, b) => (a.created_at < b.created_at ? -1 : 1))[0];
}

function wireApproval() {
  $("#approval-approve").addEventListener("click", () => firstApproval() && decideRun(firstApproval(), "approve"));
  $("#approval-always").addEventListener("click", () => firstApproval() && decideRun(firstApproval(), "approve", true));
  $("#approval-reject").addEventListener("click", () => firstApproval() && decideRun(firstApproval(), "reject"));
  $("#approval-later").addEventListener("click", () => {
    const r = firstApproval();
    if (r) runs.dismissed.add(r.id);
    renderApproval();
  });
}

// --- the Activity tab: who is doing what, and who is waiting on whom ---

const runHistory = { agent: "", group: "all", open: new Set() };

// renderHistory lists runs as a table, newest first, with how long each waited and worked.
function renderHistory() {
  const sel = $("#hist-agent");
  const names = state.agents.map((a) => a.name);
  if (sel.options.length !== names.length + 1 || names.some((n, i) => sel.options[i + 1].value !== n)) {
    sel.replaceChildren(el("option", { value: "" }, "all agents"), ...names.map((n) => el("option", { value: n }, n)));
  }
  sel.value = runHistory.agent;
  $("#hist-group").value = runHistory.group;
  const all = filterRuns(runs.list, runHistory);
  const shown = all.slice(0, 50);
  $("#hist-count").textContent = all.length > shown.length ? `showing the newest ${shown.length} of ${all.length}` : `${all.length} run${all.length === 1 ? "" : "s"}`;
  if (!shown.length) {
    $("#hist-box").replaceChildren(el("div", { class: "empty-box" }, "No runs match."));
    return;
  }
  const rows = [];
  for (const r of shown) {
    const t = runTimes(r);
    const open = runHistory.open.has(r.id);
    rows.push(
      el(
        "tr",
        { class: "hist-row" + (open ? " open" : ""), tabindex: "0", role: "button", "aria-expanded": String(open), onclick: () => toggleHistory(r.id), onkeydown: (e) => (e.key === "Enter" || e.key === " ") && (e.preventDefault(), toggleHistory(r.id)) },
        el("td", {}, timeLabel(r.created_at)),
        el("td", {}, el("strong", {}, r.agent)),
        el("td", { class: "muted" }, requesterLabel(r)),
        el("td", { class: "hist-task" }, r.task || "(no description)"),
        el("td", {}, statusBadge(r.status)),
        el("td", { class: "num" }, formatDuration(t.waited)),
        el("td", { class: "num" }, t.took == null ? "" : formatDuration(t.took))
      )
    );
    if (open) {
      rows.push(
        el(
          "tr",
          { class: "hist-detail" },
          el(
            "td",
            { colspan: "7" },
            el("div", { class: "kv" }, el("b", {}, "Task"), el("pre", { class: "raw" }, r.task || "(no description)")),
            r.error ? el("div", { class: "kv" }, el("b", {}, "Why it ended"), el("span", {}, r.error)) : null,
            el("div", { class: "kv" }, el("b", {}, "Run ID"), el("code", {}, r.id)),
            r.parent_run_id ? el("div", { class: "kv" }, el("b", {}, "Part of"), el("code", {}, r.parent_run_id)) : null,
            r.depth ? el("div", { class: "kv" }, el("b", {}, "Handed over"), el("span", {}, `${r.depth} step${r.depth === 1 ? "" : "s"} from your message`)) : null
          )
        )
      );
    }
  }
  $("#hist-box").replaceChildren(
    el(
      "table",
      { class: "table hist" },
      el("thead", {}, el("tr", {}, ...["When", "Agent", "From", "Task", "Status", "Waited", "Worked"].map((h, i) => el("th", { class: i > 4 ? "num" : "" }, h)))),
      el("tbody", {}, ...rows)
    )
  );
}

function toggleHistory(id) {
  if (runHistory.open.has(id)) runHistory.open.delete(id);
  else runHistory.open.add(id);
  renderHistory();
}


const NODE_W = 250;
const NODE_H = 96;
const GAP_X = 70;
const GAP_Y = 18;

const SVG_NS = "http://www.w3.org/2000/svg";
const svgEl = (tag, attrs = {}) => {
  const n = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
  return n;
};

const MAX_TREES = 10;

function graphRuns() {
  const cutoff = Date.now() - FINISHED_VISIBLE_MS;
  return limitTrees(
    runs.list.filter((r) => isActiveRun(r) || new Date(r.finished_at || r.created_at).getTime() > cutoff),
    MAX_TREES
  );
}

// Live trees first, then the newest.
const rootOrder = (a, b) => Number(isActiveRun(b)) - Number(isActiveRun(a)) || (a.created_at < b.created_at ? 1 : a.created_at > b.created_at ? -1 : 0);

function runNode(n) {
  const r = n.run;
  const card = el(
    "div",
    { class: `run-node run-${r.status}`, "data-run": r.id },
    el("div", { class: "run-head" }, avatarNode(r.agent), el("strong", {}, r.agent), statusBadge(r.status)),
    el("div", { class: "run-task", title: r.task || "" }, r.task || "(no description)"),
    el("div", { class: "run-foot" }, el("span", { class: "muted tiny" }, `${runWho(r)} · ${isActiveRun(r) ? runAge(r.created_at) : runStatusInfo(r.status).label}`), el("span", { class: "task-actions" }, ...runButtons(r)))
  );
  if (r.error && !isActiveRun(r)) card.title = r.error;
  card.style.left = n.col * (NODE_W + GAP_X) + "px";
  card.style.top = n.row * (NODE_H + GAP_Y) + "px";
  return card;
}

function edgePath(from, to) {
  const x1 = from.col * (NODE_W + GAP_X) + NODE_W;
  const y1 = from.row * (NODE_H + GAP_Y) + NODE_H / 2;
  const x2 = to.col * (NODE_W + GAP_X);
  const y2 = to.row * (NODE_H + GAP_Y) + NODE_H / 2;
  const mid = (x1 + x2) / 2;
  return `M${x1} ${y1} C${mid} ${y1} ${mid} ${y2} ${x2 - 2} ${y2}`;
}

function renderActivity() {
  const names = state.agents.map((a) => a.name);
  const count = (...st) => runs.list.filter((r) => st.includes(r.status)).length;
  const finished = runs.list.filter((r) => !isActiveRun(r));
  $("#activity-summary").replaceChildren(
    stat(String(count("running")), "", "Working now"),
    stat(String(count("queued", "waiting")), "", "Waiting in line or on another agent"),
    stat(String(count("awaiting_approval")), "", "Need your approval"),
    stat(String(finished.filter((r) => r.status === "done").length), "", "Finished"),
    stat(String(finished.filter((r) => r.status === "failed").length), "", "Failed")
  );
  $("#activity-agents").replaceChildren(
    ...agentLoad(runs.list, names).map((a) => {
      const busy = a.current;
      return el(
        "div",
        { class: "load-card" + (busy ? " busy" : "") },
        el("div", { class: "run-head" }, avatarNode(a.name), el("strong", {}, a.name), busy ? statusBadge(busy.status) : el("span", { class: "badge plain" }, "idle")),
        el("div", { class: "run-task" }, busy ? busy.task || "(no description)" : "Nothing to do right now."),
        el("div", { class: "muted tiny" }, [a.queued.length ? `${a.queued.length} waiting in line` : "", a.approvals.length ? `${a.approvals.length} need your approval` : ""].filter(Boolean).join(" · ") || " ")
      );
    })
  );

  renderHistory();
  const box = $("#activity-graph-box");
  const layout = layoutRuns(graphRuns(), { rootOrder });
  if (layout.nodes.length === 0) {
    box.replaceChildren(el("div", { class: "empty-box" }, el("strong", {}, "Nothing has happened recently."), el("p", { class: "muted" }, "Send a message in Chat and it shows up here as a run. When an agent hands a task to another agent, you will see an arrow from the agent that waits to the agent doing the work.")));
    return;
  }
  const width = layout.cols * (NODE_W + GAP_X) - GAP_X;
  const height = layout.rows * (NODE_H + GAP_Y) - GAP_Y;
  const at = new Map(layout.nodes.map((n) => [n.run.id, n]));
  const svg = svgEl("svg", { class: "graph-edges", width, height, viewBox: `0 0 ${width} ${height}`, "aria-hidden": "true" });
  const defs = svgEl("defs");
  const marker = svgEl("marker", { id: "arrow", viewBox: "0 0 10 10", refX: "9", refY: "5", markerWidth: "7", markerHeight: "7", orient: "auto-start-reverse" });
  marker.append(svgEl("path", { d: "M0 0L10 5L0 10z", class: "arrow-head" }));
  defs.append(marker);
  svg.append(defs);
  for (const e of layout.edges) {
    const child = at.get(e.to).run;
    svg.append(svgEl("path", { d: edgePath(at.get(e.from), at.get(e.to)), class: "edge" + (isActiveRun(child) ? " live" : ""), "marker-end": "url(#arrow)" }));
  }
  const canvas = el("div", { class: "graph" }, svg, ...layout.nodes.map(runNode));
  canvas.style.width = width + "px";
  canvas.style.height = height + "px";
  const legend = el("p", { class: "tiny muted" }, layout.edges.length ? "An arrow points from an agent that is waiting to the agent doing the work for it." : "Nothing is waiting on anyone. When an agent asks another agent for help, an arrow connects them.");
  box.replaceChildren(legend, el("div", { class: "graph-scroll" }, canvas));
}

// --- delegation settings in the agent form ---

function renderAllowList(allowNames = null) {
  const keep = allowNames || [...document.querySelectorAll("#agent-allow input:checked")].map((i) => i.value);
  const others = setup.agents.filter((a) => a.name !== editingAgent);
  $("#agent-allow").replaceChildren(
    ...(others.length
      ? others.map((a) => {
          const box = el("input", { type: "checkbox", value: a.name });
          box.checked = keep.includes(a.name);
          return el("label", { class: "check" }, box, " " + a.name);
        })
      : [el("span", { class: "muted tiny" }, "There are no other agents yet.")])
  );
  syncAllowEnabled();
}

function syncAllowEnabled() {
  const on = $("#agent-delegate").checked;
  $("#agent-allow").classList.toggle("off", !on);
  for (const i of document.querySelectorAll("#agent-allow input")) i.disabled = !on;
}

const delegationFor = () => ({ enabled: $("#agent-delegate").checked, allow: [...document.querySelectorAll("#agent-allow input:checked")].map((i) => i.value) });

// delegationText summarises an agent's delegation settings for the agents table.
function delegationText(a) {
  const d = a.delegation || {};
  if (!d.enabled) return "no";
  const names = (d.allow || []).map((id) => (setup.agents.find((x) => x.id === id) || {}).name).filter(Boolean);
  return names.length ? `yes: ${names.join(", ")}` : "yes: asks you first";
}

// --- tabs and startup ---

function showTab(name) {
  state.tab = name;
  for (const b of document.querySelectorAll(".tab")) b.classList.toggle("active", b.dataset.tab === name);
  for (const v of document.querySelectorAll(".view")) v.classList.toggle("hidden", v.id !== `view-${name}`);
  if (name === "setup" || name === "agents") refreshAll();
  if (name === "memory") renderMemory();
  if (name === "activity") renderActivity();
  if (name === "chat") {
    renderMessages();
    $("#input").focus();
  }
}

async function start() {
  for (const b of document.querySelectorAll(".tab")) b.addEventListener("click", () => showTab(b.dataset.tab));
  wireComposer();
  applyTheme(document.documentElement.dataset.theme || "light", false);
  $("#theme").addEventListener("click", () => applyTheme(document.documentElement.dataset.theme === "dark" ? "light" : "dark"));
  $("#send").replaceChildren(icon(...ICONS.send));
  $("#scrim").addEventListener("click", closeInspector);
  $("#inspector-close").addEventListener("click", closeInspector);
  $("#inspector-copy-json").addEventListener("click", (e) => inspectorSnap && copyInspector(e.currentTarget, JSON.stringify(inspectorSnap, null, 2)));
  $("#inspector-copy-text").addEventListener("click", (e) => inspectorSnap && copyInspector(e.currentTarget, promptText(inspectorSnap)));
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !$("#inspector").classList.contains("hidden")) closeInspector();
  });
  // links and buttons marked data-goto switch tabs
  document.addEventListener("click", (e) => {
    const g = e.target.closest("[data-goto]");
    if (g) {
      e.preventDefault();
      showTab(g.dataset.goto);
    }
  });
  $("#hist-agent").addEventListener("change", (e) => ((runHistory.agent = e.target.value), renderHistory()));
  $("#hist-group").addEventListener("change", (e) => ((runHistory.group = e.target.value), renderHistory()));
  $("#agent-select").addEventListener("change", (e) => selectAgent(e.target.value));
  $("#connect-ollama").addEventListener("click", connectOllama);
  $("#connect-claude").addEventListener("click", connectClaude);
  $("#claude-key").addEventListener("keydown", (e) => e.key === "Enter" && (e.preventDefault(), connectClaude()));
  $("#model-provider").addEventListener("change", async () => {
    await loadInstalled($("#model-provider").value);
    renderStep2();
  });
  for (const id of ["#browse-kind", "#browse-fit", "#browse-filter"]) $(id).addEventListener("input", () => setup.catalog && renderStep2());
  $("#model-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const provider = $("#model-provider").value;
    const name = $("#model-name").value.trim();
    if (!provider || !name) return showBanner("Connect an AI in step 1, then type the name of a model.");
    if (await installModel(provider, name, $("#browse-progress"))) {
      $("#model-name").value = "";
      await refreshAll();
    }
  });
  $("#use-form").addEventListener("submit", useModel);
  $("#use-agent").addEventListener("change", () => {
    const a = setup.agents.find((x) => x.name === $("#use-agent").value);
    if (a && realModels().some((m) => m.id === a.model)) $("#use-model").value = a.model;
  });
  $("#agent-form").addEventListener("submit", saveAgent);
  $("#agent-delegate").addEventListener("change", syncAllowEnabled);
  wireApproval();
  $("#agent-cancel").addEventListener("click", resetAgentForm);
  $("#embedding-form").addEventListener("submit", setupEmbeddings);
  $("#memory-agent").addEventListener("change", loadFacts);
  $("#memory-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const input = $("#memory-input");
    if (!input.value.trim()) return;
    try {
      await api("/v1/knowledge", { method: "POST", body: { agent: $("#memory-agent").value, content: input.value } });
      input.value = "";
      await loadFacts();
    } catch (err) {
      showBanner(err.message);
    }
  });

  if (!token) {
    setConnected(false);
    showBanner("This page needs to be opened with `crux ui` so it can sign in to your local daemon.");
    return;
  }
  await loadAgents();
  api("/v1/providers").then((p) => (runs.providers = p)).catch(() => {});
  connectEvents();
  renderMessages();
  updateHint();
  $("#input").focus();
  setInterval(() => {
    if (document.visibilityState !== "visible") return;
    renderAgentTasks(); // ages tick on
    if (state.tab === "activity") renderActivity();
  }, 5000);

  setInterval(() => {
    if (document.visibilityState !== "visible" || state.sending) return;
    if (installing) return;
    loadAgents(); // also refreshes the Setup and Agents tabs when one of them is open
  }, 10000);
}

start();
