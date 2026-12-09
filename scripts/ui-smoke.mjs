// End-to-end check of the Crux web UI, driven through the DevTools protocol of a headless
// Edge or Chrome that listens on port 9333. Needs Node 22+. Steps:
//   1. start a throwaway daemon:  $env:CRUX_HOME=<tmp>; $env:CRUX_ADDR="127.0.0.1:2795"
//      crux init; crux agent create coder --model stub/echo
//   2. start the browser:  msedge --headless=new --remote-debugging-port=9333 --user-data-dir=<tmp> about:blank
//   3. node scripts/ui-smoke.mjs "$(crux ui --no-open)" <screenshot-dir>
// Optional: run `node scripts/fake-ollama.mjs` first and set FAKE_OLLAMA_URL=http://127.0.0.1:11999
// to also check browsing and installing Ollama models and embeddings setup.
// It exercises sign-in, streaming, @agent: routing, autocomplete, error display, the status
// page and the memory page, and takes screenshots.
import { writeFileSync } from "node:fs";

const [, , pageUrl, outDir] = process.argv;
const CDP = "http://127.0.0.1:9333";

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function target() {
  for (let i = 0; i < 40; i++) {
    try {
      const list = await (await fetch(`${CDP}/json/list`)).json();
      const page = list.find((t) => t.type === "page");
      if (page) return page.webSocketDebuggerUrl;
    } catch {}
    await sleep(250);
  }
  throw new Error("no browser page");
}

const ws = new WebSocket(await target());
await new Promise((r) => (ws.onopen = r));
let id = 0;
const waiting = new Map();
const consoleMessages = [];
ws.onmessage = (m) => {
  const msg = JSON.parse(m.data);
  if (msg.id && waiting.has(msg.id)) {
    waiting.get(msg.id)(msg);
    waiting.delete(msg.id);
  } else if (msg.method === "Runtime.consoleAPICalled") {
    consoleMessages.push(msg.params.args.map((a) => a.value ?? a.description).join(" "));
  } else if (msg.method === "Runtime.exceptionThrown") {
    consoleMessages.push("EXCEPTION: " + msg.params.exceptionDetails.text + " " + (msg.params.exceptionDetails.exception?.description || ""));
  }
};
const send = (method, params = {}) =>
  new Promise((resolve) => {
    const myId = ++id;
    waiting.set(myId, resolve);
    ws.send(JSON.stringify({ id: myId, method, params }));
  });
const evalJS = async (expr) => {
  const r = await send("Runtime.evaluate", { expression: expr, awaitPromise: true, returnByValue: true });
  if (r.result.exceptionDetails) throw new Error(JSON.stringify(r.result.exceptionDetails));
  return r.result.result.value;
};
const shot = async (name) => {
  const r = await send("Page.captureScreenshot", { format: "png" });
  writeFileSync(`${outDir}/${name}.png`, Buffer.from(r.result.data, "base64"));
};
const typeAndSend = async (text) => {
  await evalJS(`(() => { const t = document.querySelector('#input'); t.focus(); t.value = ${JSON.stringify(text)}; t.dispatchEvent(new Event('input', {bubbles:true})); })()`);
};
const submit = () => evalJS(`document.querySelector('#composer').requestSubmit()`);
// idle waits until the page has finished its current turn, so the next message is not dropped.
const idle = () => until(`!document.querySelector('#send').disabled`, 8000);
const text = (sel) => evalJS(`document.querySelector(${JSON.stringify(sel)}).innerText`);
// until polls a page expression until it is truthy (or the time runs out) and returns its last value.
const until = async (expr, ms = 5000) => {
  const end = Date.now() + ms;
  let v;
  do {
    v = await evalJS(expr);
    if (v) return v;
    await sleep(100);
  } while (Date.now() < end);
  return v;
};
const api = (method, path, body) => evalJS(`fetch(${JSON.stringify(path)}, { method: ${JSON.stringify(method)}, headers: { Authorization: 'Bearer ' + sessionStorage.getItem('crux-token'), 'Content-Type': 'application/json' }, body: ${body ? JSON.stringify(JSON.stringify(body)) : "undefined"} }).then((r) => r.json())`);

const results = [];
const check = (name, ok, detail = "") => {
  results.push({ name, ok });
  console.log(`${ok ? "PASS" : "FAIL"}  ${name}${ok ? "" : "  -> " + detail}`);
};

await send("Runtime.enable");
await send("Page.enable");
await send("Emulation.setDeviceMetricsOverride", { width: 1200, height: 760, deviceScaleFactor: 1, mobile: false });
await send("Page.navigate", { url: pageUrl });
await sleep(2500);

// 1. Signed in, agents listed, token removed from the address bar.
const url = await evalJS("location.href");
check("token is removed from the address bar", !url.includes("token"), url);
const agents = await text("#agent-list");
check("agent list shows main and coder", agents.includes("main") && agents.includes("coder"), agents);
check("connection indicator says connected", (await text("#conn")).includes("connected"));
check("a new user is told they are on a test model", !(await evalJS(`document.querySelector('#chat-callout').classList.contains('hidden')`)) && (await text("#chat-callout")).includes("Connect a real AI"));
check("the empty chat offers things to try", (await text("#messages")).includes("Say hello to main") && (await evalJS(`document.querySelectorAll('#messages .example').length`)) === 3);
await shot("01-chat-initial");

// 2. Send a message to the viewed (default) agent and watch it stream.
await typeAndSend("hello from the browser");
check("route hint names the viewed agent", (await text("#route-hint")).includes("Sending to main"));
await submit();
await sleep(1800);
let msgs = await text("#messages");
check("the reply streams in", msgs.includes("echo: hello from the browser"), msgs);
check("the user's message is shown once", (msgs.match(/hello from the browser/g) || []).length === 2 /* user + echo */, msgs);
await shot("02-after-send");

// 2b. The "i" button on a message opens the context inspector.
check("every stored message has an i button", (await evalJS(`document.querySelectorAll('#messages .info-btn').length`)) === 2);
await evalJS(`document.querySelector('#messages .msg.assistant .info-btn').click()`);
await sleep(700);
const insp = await text("#inspector");
check("the inspector opens", !(await evalJS(`document.querySelector('#inspector').classList.contains('hidden')`)));
check("the inspector shows the model and the thread decision", insp.includes("stub/echo") && /thread/i.test(insp), insp.slice(0, 200));
check("the inspector shows the persona in the system prompt", insp.includes("You are a helpful assistant."), insp);
check("the inspector shows the message sent", insp.includes("hello from the browser"), insp);
check("the inspector shows token stats", /tokens/.test(insp) && /window/i.test(insp), insp);
check("the usage bar has segments", (await evalJS(`document.querySelectorAll('#inspector .bar .seg').length`)) >= 2);
await shot("02b-inspector");
await evalJS(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))`);
await sleep(200);
check("Escape closes the inspector", await evalJS(`document.querySelector('#inspector').classList.contains('hidden')`));
await evalJS(`document.querySelector('#messages .msg.user .info-btn').click()`);
await sleep(600);
check("the i button on your own message works too", (await text("#inspector")).includes("hello from the browser"));
await evalJS(`document.querySelector('#scrim').click()`);

// 2c. Light and dark theme.
const before = await evalJS(`document.documentElement.dataset.theme`);
await evalJS(`document.querySelector('#theme').click()`);
const after = await evalJS(`document.documentElement.dataset.theme`);
check("the theme button switches between light and dark", before !== after && ["light", "dark"].includes(after), `${before} -> ${after}`);
check("the choice is remembered", (await evalJS(`localStorage.getItem('crux-theme')`)) === after);
await sleep(300);
await shot("02c-theme-" + after);
await evalJS(`document.querySelector('#theme').click()`);

// 3. Routing by a leading mention moves to that agent, like `crux ask`.
await typeAndSend("@agent:coder routed by mention");
check("hint shows the mention route", (await text("#route-hint")).includes("Will be sent to coder"));
await submit();
await sleep(1800);
const title = await text("#chat-title");
msgs = await text("#messages");
check("the view switches to coder", title.startsWith("coder"), title);
check("coder answered", msgs.includes("echo: @agent:coder routed by mention"), msgs);

// 4. Autocomplete for @agent:
await typeAndSend("@agent:");
await sleep(200);
const menu = await text("#mention-menu");
check("typing @agent: opens the agent menu", menu.includes("@agent:main") && menu.includes("@agent:coder"), menu);
await shot("03-mention-menu");
await evalJS(`(() => { const t = document.querySelector('#input'); t.value = ''; t.dispatchEvent(new Event('input', {bubbles:true})); })()`);

// 5. Unknown agent shows an error instead of failing silently.
await typeAndSend("@agent:ghost hello");
await submit();
await sleep(800);
msgs = await text("#messages");
check("an unknown agent is reported", msgs.includes('unknown agent "ghost"'), msgs);
await shot("04-unknown-agent");

// 6. Setup tab: a newcomer sees the three steps, with nothing connected yet.
await evalJS(`document.querySelector('[data-tab=setup]').click()`);
await sleep(1000);
const setupText = await text("#view-setup");
check("the Setup tab explains the three steps", setupText.includes("Choose where the AI runs") && setupText.includes("Get a model") && setupText.includes("Give it to an agent"), setupText.slice(0, 300));
check("both AI services are offered in plain words", setupText.includes("on your computer") && setupText.includes("in the cloud") && setupText.includes("API key"));
check("later steps wait for earlier ones", (await text("#step2-empty")).includes("Connect an AI in step 1") && (await text("#step3-empty")).includes("Add a model in step 2"));
check("memory search shows the built-in helper", (await text("#status-embeddings")).includes("built-in"), await text("#status-embeddings"));
check("no stray 'null' text on the Setup page", !/null/.test(setupText), setupText.slice(0, 400));
await shot("05-setup");
await evalJS(`document.querySelector('[data-tab=help]').click()`);
await sleep(300);
const help = await text("#view-help");
check("the Help tab has a glossary and a walkthrough", /context window/i.test(help) && /what happens when you send a message/i.test(help));
check("the glossary is fully visible, not squeezed", (await evalJS(`document.querySelector('#view-help .glossary').getBoundingClientRect().height`)) > 300, String(await evalJS(`document.querySelector('#view-help .glossary').getBoundingClientRect().height`)));
await shot("05-help");

// 6b. Agents tab: create, edit and delete without touching a real model.
await evalJS(`window.confirm = () => true; window.alert = () => {}`);
const fill = (sel, v) => evalJS(`(() => { const e = document.querySelector(${JSON.stringify(sel)}); e.value = ${JSON.stringify(v)}; e.dispatchEvent(new Event('input', {bubbles:true})); e.dispatchEvent(new Event('change', {bubbles:true})); })()`);
await evalJS(`document.querySelector('[data-tab=agents]').click()`);
await sleep(900);
check("the Agents tab explains what an agent is", (await text("#view-agents")).includes("named assistant"));
await fill("#agent-name", "writer");
await fill("#agent-persona", "You write short poems.");
await evalJS(`document.querySelector('#agent-form').requestSubmit()`);
await sleep(900);
check("an agent can be created from the UI", (await text("#agents-table")).includes("writer"), await text("#agents-table"));
await evalJS(`[...document.querySelectorAll('#agents-table tr')].find((r) => r.innerText.includes('writer')).querySelectorAll('.link-btn')[1].click()`);
await sleep(300);
check("editing fills the form and locks the name", (await evalJS(`document.querySelector('#agent-persona').value`)) === "You write short poems." && (await evalJS(`document.querySelector('#agent-name').disabled`)));
await fill("#agent-persona", "You write long poems.");
await evalJS(`document.querySelector('#agent-form').requestSubmit()`);
await sleep(900);
const edited = await evalJS(`fetch('/v1/agents/writer', { headers: { Authorization: 'Bearer ' + sessionStorage.getItem('crux-token') } }).then((r) => r.json())`);
check("an agent's persona can be changed from the UI", edited.persona === "You write long poems.", JSON.stringify(edited));
await evalJS(`[...document.querySelectorAll('#agents-table tr')].find((r) => r.innerText.includes('writer')).querySelector('.link-btn.danger').click()`);
await sleep(900);
check("an agent can be deleted from the UI", !(await text("#agents-table")).includes("writer"));
check("the default agent has no delete button", await evalJS(`![...document.querySelectorAll('#agents-table tr')].find((r) => r.innerText.includes('default')).querySelector('.link-btn.danger')`));
await shot("05b-agents");

// 6b2. Agents working together: delegation, approval, the graph, and the task list with cancel.
await evalJS(`[...document.querySelectorAll('#agents-table tr')].find((r) => r.innerText.includes('main')).querySelectorAll('.link-btn')[1].click()`);
await sleep(300);
check("delegation is off by default", !(await evalJS(`document.querySelector('#agent-delegate').checked`)) && (await evalJS(`document.querySelector('#agent-allow').classList.contains('off')`)));
await evalJS(`document.querySelector('#agent-delegate').click()`);
check("turning delegation on enables the allowed-agents list", !(await evalJS(`document.querySelector('#agent-allow').classList.contains('off')`)) && (await text("#agent-allow")).includes("coder"));
await shot("05b2-delegation-form");
await evalJS(`document.querySelector('#agent-form').requestSubmit()`);
await sleep(900);
check("the agents table says who can ask whom", (await text("#agents-table")).includes("yes: asks you first"), await text("#agents-table"));

await evalJS(`document.querySelector('[data-tab=chat]').click()`);
await evalJS(`[...document.querySelectorAll('#agent-list .agent-btn')].find((b) => b.innerText.includes('main')).click()`);
await sleep(500);
await typeAndSend("delegate to coder: write a haiku");
await submit();
check("asking for an agent that is not on the list opens the approval popup", await until(`!document.querySelector('#approval').classList.contains('hidden')`), "popup never opened");
const pop = await text("#approval");
check("the popup says who wants to ask whom, and what for", pop.includes("Agent main") && pop.includes("agent coder") && pop.includes("write a haiku"), pop);
check("the popup says where the other agent runs", /runs on your computer/.test(pop), pop);
check("the Activity tab shows a count that needs attention", (await evalJS(`document.querySelector('#activity-count').classList.contains('alert')`)));
check("the sender waits while it is not answered", (await evalJS(`document.querySelector('#send').disabled`)));
await shot("05b3-approval");
await evalJS(`document.querySelector('#approval-approve').click()`);
check("approving lets the work go ahead and the answer comes back", await until(`document.querySelector('#messages').innerText.includes('Reply from coder')`), await text("#messages"));
msgs = await text("#messages");
check("the popup closes after the answer", await evalJS(`document.querySelector('#approval').classList.contains('hidden')`));
check("the chat notes what was handed off", msgs.includes("Asked agent coder: write a haiku"), msgs);
await sleep(300);
await evalJS(`[...document.querySelectorAll('#agent-list .agent-btn')].find((b) => b.innerText.includes('coder')).click()`);
await sleep(600);
msgs = await text("#messages");
check("the other agent's chat shows the task, labelled with who sent it", msgs.includes("Task from agent main") && msgs.includes("write a haiku"), msgs);
await shot("05b4-coder-chat");

await evalJS(`document.querySelector('[data-tab=activity]').click()`);
await sleep(600);
check("the Activity tab draws a node per run", (await evalJS(`document.querySelectorAll('#activity-graph-box .run-node').length`)) >= 2);
check("an arrow joins the waiting run to the one it waited on", (await evalJS(`document.querySelectorAll('#activity-graph-box .edge').length`)) >= 1);
check("the Activity tab lists every agent", (await text("#activity-agents")).includes("main") && (await text("#activity-agents")).includes("coder") && (await text("#activity-agents")).includes("idle"));
check("no stray 'null' on the Activity page", !/null/.test(await text("#view-activity")));
await shot("05b5-activity");

// Rejecting tells the asking agent.
await evalJS(`document.querySelector('[data-tab=chat]').click()`);
await evalJS(`[...document.querySelectorAll('#agent-list .agent-btn')].find((b) => b.innerText.includes('main')).click()`);
await sleep(400);
await idle();
await typeAndSend("delegate to coder: second job");
await submit();
await until(`!document.querySelector('#approval').classList.contains('hidden')`);
await evalJS(`document.querySelector('#approval-reject').click()`);
check("rejecting is reported to the asking agent", await until(`document.querySelector('#messages').innerText.includes('declined')`), await text("#messages"));

// "Always allow" remembers it: the next request needs no popup.
await idle();
await typeAndSend("delegate to coder: third job");
await submit();
await until(`!document.querySelector('#approval').classList.contains('hidden')`);
await evalJS(`document.querySelector('#approval-always').click()`);
check("always-allow lets that one through", await until(`(document.querySelector('#messages').innerText.match(/Reply from coder/g) || []).length >= 2`), await text("#messages"));
const allowed = await api("GET", "/v1/agents/main");
check("the allowlist now has coder", allowed.delegation.allow.length === 1, JSON.stringify(allowed.delegation));
await idle();
await typeAndSend("delegate to coder: fourth job");
await submit();
check("an allowed agent is asked without a popup", await until(`(document.querySelector('#messages').innerText.match(/Reply from coder/g) || []).length >= 3`, 6000) && await evalJS(`document.querySelector('#approval').classList.contains('hidden')`), await text("#messages"));

// An agent works on one thing at a time; the rest wait, and each can be cancelled from its window.
await evalJS(`[...document.querySelectorAll('#agent-list .agent-btn')].find((b) => b.innerText.includes('coder')).click()`);
await sleep(400);
const longText = "alpha ".repeat(400);
await evalJS(`window.__a1 = fetch('/v1/ask', { method: 'POST', headers: { Authorization: 'Bearer ' + sessionStorage.getItem('crux-token'), 'Content-Type': 'application/json' }, body: JSON.stringify({ agent: 'coder', message: ${JSON.stringify(longText)}, stream: false }) }).then((r) => r.json()); true`);
await sleep(500);
await evalJS(`window.__a2 = fetch('/v1/ask', { method: 'POST', headers: { Authorization: 'Bearer ' + sessionStorage.getItem('crux-token'), 'Content-Type': 'application/json' }, body: JSON.stringify({ agent: 'coder', message: 'queued behind', stream: false }) }).then((r) => r.json()); true`);
check("an agent's window lists its tasks, one working and one waiting", await until(`!document.querySelector('#agent-tasks').classList.contains('hidden') && document.querySelectorAll('#agent-tasks .task-row').length === 2`), await text("#agent-tasks"));
const tasks = await text("#agent-tasks");
check("the task list says which is working and which waits in line", tasks.includes("working") && tasks.includes("waiting its turn") && tasks.includes("2 tasks"), tasks);
await shot("05b6-task-list");
await evalJS(`[...document.querySelectorAll('#agent-tasks .task-row')].find((r) => r.innerText.includes('waiting its turn')).querySelector('.link-btn.danger').click()`);
check("a waiting task can be cancelled", await until(`document.querySelectorAll('#agent-tasks .task-row').length === 1`), await text("#agent-tasks"));
await evalJS(`document.querySelector('#agent-tasks .link-btn.danger').click()`);
check("the running task can be stopped", await until(`document.querySelector('#agent-tasks').classList.contains('hidden')`), await text("#agent-tasks"));
const second = await evalJS(`window.__a2.then((r) => r.error ? r.error.code : 'ok')`);
check("the cancelled waiting message was never sent", second === "cancelled", second);
await sleep(500);
check("a stopped reply is kept and marked cut off", (await text("#messages")).includes("cut off"), (await text("#messages")).slice(-300));

// 6c. Connect Ollama (an unreachable address first, then the fake), get models, give one to an agent.
await evalJS(`document.querySelector('[data-tab=setup]').click()`);
await sleep(700);
await fill("#ollama-endpoint", "http://127.0.0.1:1");
await evalJS(`document.querySelector('#connect-ollama').click()`);
await sleep(1500);
check("an unreachable Ollama is explained, not hidden", (await text("#banner")).includes("can't reach") && (await text("#ollama-state")).includes("Recheck"), await text("#banner"));
await evalJS(`[...document.querySelectorAll('#ollama-state button')].find((b) => b.innerText.includes('Disconnect')).click()`);
await sleep(900);
check("Ollama can be disconnected", !(await text("#ollama-state")).includes("Connected"));
if (process.env.FAKE_OLLAMA_URL) {
  await fill("#ollama-endpoint", process.env.FAKE_OLLAMA_URL);
  await evalJS(`document.querySelector('#connect-ollama').click()`);
  await sleep(1500);
  check("Ollama connects and shows as working", (await text("#ollama-state")).includes("Connected") && (await text("#ollama-state")).includes("working"), await text("#ollama-state"));
  const steps = await text("#steps");
  check("step 1 is ticked off", steps.includes("✓"), steps);
  await evalJS(`document.querySelector('#step-2').scrollIntoView()`);
  const catalog = await text("#browse-table");
  check("recommended models are listed with a plain-language fit", catalog.includes("llama3.2") && /comfortably|may be slow|Unknown/.test(catalog) && catalog.includes("Recommended"), catalog.slice(0, 300));
  check("models already in Ollama are listed", (await evalJS(`document.querySelector('#browse-installed').textContent`)).includes("preinstalled:1b"));
  await fill("#browse-filter", "llama3.2:1b");
  await sleep(200);
  check("the search narrows the list", !(await text("#browse-table")).includes("qwen2.5"), await text("#browse-table"));
  await evalJS(`[...document.querySelectorAll('#browse-table tr')].find((r) => r.innerText.includes('llama3.2:1b')).querySelector('button').click()`);
  await sleep(1800);
  check("a model downloads and is added", (await text("#models-table")).includes("ollama/llama3.2:1b") && (await text("#browse-progress")).includes("Added"), (await text("#models-table")) + (await text("#browse-progress")));
  check("a plain 'Remembers' column shows the context window", /tokens \(about/.test(await text("#models-table")), await text("#models-table"));
  check("step 3 offers the new model", (await evalJS(`[...document.querySelectorAll('#use-model option')].map((o) => o.value).includes('ollama/llama3.2:1b')`)));
  await fill("#use-agent", "main");
  await fill("#use-model", "ollama/llama3.2:1b");
  await evalJS(`document.querySelector('#use-form').requestSubmit()`);
  await sleep(1000);
  check("an agent can be given the model", (await text("#use-done")).includes("main now answers with ollama/llama3.2:1b"), await text("#use-done"));
  const mainAgent = await evalJS(`fetch('/v1/agents/main', { headers: { Authorization: 'Bearer ' + sessionStorage.getItem('crux-token') } }).then((r) => r.json())`);
  check("the agent really switched", mainAgent.model === "ollama/llama3.2:1b", JSON.stringify(mainAgent));
  check("all three steps are done", (await text("#steps")).includes("All set"), await text("#steps"));
  await fill("#browse-filter", "nomic");
  await fill("#browse-kind", "embedding");
  await sleep(200);
  await evalJS(`[...document.querySelectorAll('#browse-table tr')].find((r) => r.innerText.includes('nomic-embed-text')).querySelector('button').click()`);
  await sleep(1800);
  check("memory search can be set up from the list", (await text("#status-embeddings")).includes("ollama/nomic-embed-text"), await text("#status-embeddings"));
  check("no stray 'null' text after setting up", !/null/.test(await text("#view-setup")));
  await shot("05c-setup-done");
  // The chat no longer says it is a test model once the agent has a real one.
  await evalJS(`document.querySelector('[data-tab=chat]').click()`);
  await evalJS(`[...document.querySelectorAll('#agent-list .agent-btn')].find((b) => b.innerText.includes('main')).click()`);
  await sleep(700);
  check("the test-model notice disappears in chat", await evalJS(`document.querySelector('#chat-callout').classList.contains('hidden')`));
}

// 7. Memory tab: add, list, delete.
await evalJS(`document.querySelector('[data-tab=memory]').click()`);
await sleep(600);
await evalJS(`(() => { const i = document.querySelector('#memory-input'); i.value = 'I prefer tabs over spaces'; document.querySelector('#memory-form').requestSubmit(); })()`);
await sleep(700);
const memory = await text("#memory-list");
check("a remembered fact is listed", memory.includes("I prefer tabs over spaces"), memory);
await shot("06-memory");
await evalJS(`window.confirm = () => true`);
await evalJS(`document.querySelector('#memory-list .link-btn.danger').click()`);
await sleep(600);
check("a fact can be forgotten", !(await text("#memory-list")).includes("tabs over spaces"));

// 8. A narrow window (a phone or a small browser window): the agent list becomes a dropdown.
await send("Emulation.setDeviceMetricsOverride", { width: 420, height: 800, deviceScaleFactor: 1, mobile: false });
await evalJS(`document.querySelector('[data-tab=chat]').click()`);
await sleep(500);
check("on a narrow screen the agent dropdown replaces the side list", (await evalJS(`getComputedStyle(document.querySelector('#agent-select')).display`)) !== "none" && (await evalJS(`getComputedStyle(document.querySelector('.agents')).display`)) === "none");
check("nothing overflows sideways on a narrow screen", await evalJS(`document.documentElement.scrollWidth <= window.innerWidth + 1`), String(await evalJS(`document.documentElement.scrollWidth`)));
await shot("08-narrow-chat");
await evalJS(`document.querySelector('[data-tab=setup]').click()`);
await sleep(600);
check("the Setup page fits a narrow screen", await evalJS(`document.querySelector('#view-setup').scrollWidth <= document.querySelector('#view-setup').clientWidth + 1`), String(await evalJS(`document.querySelector('#view-setup').scrollWidth`)));
await shot("08-narrow-setup");
await send("Emulation.setDeviceMetricsOverride", { width: 1200, height: 760, deviceScaleFactor: 1, mobile: false });

const errors = consoleMessages.filter((m) => /EXCEPTION|Refused|Error/i.test(m));
check("no console errors or CSP violations", errors.length === 0, errors.join(" | "));

const failed = results.filter((r) => !r.ok).length;
console.log(`\n${results.length - failed}/${results.length} checks passed`);
ws.close();
process.exit(failed ? 1 : 0);
