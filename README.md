# Crux

A local-first AI engine. An always-running daemon owns your agents, their conversations, the context sent to models and what is learned about you; the CLI and a small web UI are thin clients. You talk to agents, never to "conversations".

**Status: v1 feature complete (M0 to M5).** See [docs/ROADMAP.md](docs/ROADMAP.md) for exactly what was verified and what was not. In short: everything is tested against fakes and scripted models, but real Ollama and a successful real Claude call have not been exercised yet.

## Try it (Windows, Go 1.27+)

```powershell
go build -o bin\crux.exe .\cmd\crux
.\bin\crux.exe init                         # creates the default agent (a stub model at first)
.\bin\crux.exe ask "hello"                  # the daemon starts on demand

# real models
.\bin\crux.exe providers add ollama         # install Ollama first: https://ollama.com
.\bin\crux.exe models add ollama llama3.2:3b --bind main
.\bin\crux.exe embeddings setup             # small local model used to organise conversations

.\bin\crux.exe providers add anthropic      # asks for your API key; stored in the OS keychain
.\bin\crux.exe models add anthropic <claude-model> --bind main

.\bin\crux.exe agent create coder --model ollama/llama3.2:3b
.\bin\crux.exe ask "@agent:coder write a hello world in Go"
.\bin\crux.exe ui                           # the web UI
.\bin\crux.exe doctor                       # check everything
```

Always quote the message: in PowerShell an unquoted `@name` is splatting syntax.

Data lives in `~/.crux` (override with `CRUX_HOME`); the daemon listens on `127.0.0.1:2789` (override with `CRUX_ADDR`) and requires the local token in `~/.crux/token`.

## Docs
[docs/README.md](docs/README.md) indexes the scope, entities, CLI, conversation internals, knowledge, architecture and roadmap.

## Develop

```powershell
go vet ./...
go test ./...                               # includes the web UI helper tests when Node is installed
node scripts/ui-smoke.mjs                   # see the script header: drives the UI in headless Edge or Chrome
```
