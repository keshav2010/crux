// A tiny stand-in for an Ollama server, for the UI smoke test (no real models are involved).
// Usage: node scripts/fake-ollama.mjs [port]   (default 11999)
// It already "has" one model (preinstalled:1b); pulling any other name installs it.
import { createServer } from "node:http";

const installed = new Map([["preinstalled:1b", 1.2e9]]);
const port = Number(process.argv[2] || 11999);

const readBody = (req) =>
  new Promise((resolve) => {
    let s = "";
    req.on("data", (c) => (s += c));
    req.on("end", () => resolve(s ? JSON.parse(s) : {}));
  });

createServer(async (req, res) => {
  const url = req.url.split("?")[0];
  const body = req.method === "GET" ? {} : await readBody(req);
  const json = (o, code = 200) => {
    res.writeHead(code, { "Content-Type": "application/json" });
    res.end(JSON.stringify(o));
  };
  if (url === "/api/version") return json({ version: "0.5.0" });
  if (url === "/api/tags") return json({ models: [...installed].map(([name, size]) => ({ name, size })) });
  if (url === "/api/show") return installed.has(body.model) ? json({ model_info: { "llama.context_length": 8192 }, capabilities: ["completion"] }) : json({ error: "model not found" }, 404);
  if (url === "/api/embed") return json({ embeddings: (body.input || []).map(() => [0.1, 0.2, 0.3]) });
  if (url === "/api/delete") return installed.delete(body.model), json({});
  if (url === "/api/pull") {
    res.writeHead(200, { "Content-Type": "application/x-ndjson" });
    const line = (o) => res.write(JSON.stringify(o) + "\n");
    line({ status: "pulling manifest" });
    if (!installed.has(body.model)) {
      for (const done of [25, 50, 100]) {
        await new Promise((r) => setTimeout(r, 150));
        line({ status: "pulling layer", total: 100, completed: done });
      }
      installed.set(body.model, 1e9);
    }
    line({ status: "success" });
    return res.end();
  }
  json({ error: "not implemented" }, 404);
}).listen(port, "127.0.0.1", () => console.log(`fake ollama on ${port}`));
