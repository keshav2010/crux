# 0001: Go, single binary (CLI and daemon)

Status: accepted

## Context
Crux is a local daemon with a CLI client, comparable to Ollama or Docker. It streams tokens, runs long-lived tasks and must be easy to install on Windows. Code is written mostly by coding agents.

## Decision
Use Go. Ship one binary, `crux`, that is both CLI and daemon. Use Python sidecars only where ML tooling requires it (video, possibly STT). Build a TypeScript web UI later against the generated OpenAPI client.

## Consequences
- Easy distribution (static binary, no runtime).
- No LangGraph; we write a small workflow runtime when agents arrive.
- No embedded Qdrant; vector store sits behind an interface and defaults to an embedded Go option or a local Qdrant server.
- Provider SDKs: official Anthropic Go SDK and the Ollama Go API package, behind our own Provider interface. No LiteLLM for now.
