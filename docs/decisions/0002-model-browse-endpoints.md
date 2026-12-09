# 0002: Browsing models, without a network model library

Status: accepted (requested by the user; additive, no existing contract changed)

## Context
The web UI should let a user browse Ollama models and set them up. Ollama has no official public API for its model library, and AGENTS.md allows no outbound network calls other than to configured providers, so Crux must not scrape ollama.com.

## Decision
- A built-in catalog of well-known Ollama models (`internal/hardware/catalog.go`) with approximate sizes, kind (chat, vision, embedding) and a RAM fit label. Served by `GET /v1/catalog`. It is guidance only; any model name can still be added by hand.
- An optional provider interface, `provider.Lister` (`ListInstalled`), next to `Checker` and `Manager`. The Ollama adapter implements it with `GET /api/tags`. Served by `GET /v1/providers/{name}/installed`, so models installed outside Crux can be registered without a download.
- The `Provider` interface, entities and CLI commands are unchanged. Installing and embeddings setup reuse `POST /v1/models` and `POST /v1/embeddings`.

## Consequences
- The catalog goes stale; refreshing it is a code change. Sizes are approximate and the fit rule uses RAM only (no GPU detection).
- A CLI counterpart (`crux models browse`) is not built; the endpoints make it easy to add.
