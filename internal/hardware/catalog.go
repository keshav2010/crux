package hardware

import "sort"

// Fit says how comfortably a model should run on this machine.
const (
	FitGood    = "good"    // plenty of memory left over
	FitTight   = "tight"   // fits, but expect it to be slow or to crowd other programs
	FitTooBig  = "too_big" // unlikely to run
	FitUnknown = "unknown" // RAM could not be detected
)

// Kind of model.
const (
	KindChat      = "chat"
	KindEmbedding = "embedding"
)

// CatalogEntry is a well-known Ollama model. The catalog is built in: Crux makes no network
// calls to a model library (see AGENTS.md), so it can only suggest what it ships with. Any other
// model name can still be typed in by hand. Sizes are approximate. The list was written from
// memory of the Ollama library and has not been checked against it, so a tag may need correcting.
type CatalogEntry struct {
	Model  string  `json:"model"`
	Kind   string  `json:"kind"`
	SizeGB float64 `json:"size_gb"` // approximate download size of the default 4-bit build
	Vision bool    `json:"vision,omitempty"`
	Note   string  `json:"note"`
	Fit    string  `json:"fit"`
}

var catalog = []CatalogEntry{
	{Model: "llama3.2:1b", Kind: KindChat, SizeGB: 1.3, Note: "Meta, tiny and fast"},
	{Model: "llama3.2:3b", Kind: KindChat, SizeGB: 2.0, Note: "Meta, good small all-rounder"},
	{Model: "llama3.1:8b", Kind: KindChat, SizeGB: 4.9, Note: "Meta, strong general model"},
	{Model: "qwen2.5:0.5b", Kind: KindChat, SizeGB: 0.4, Note: "Alibaba, smallest usable chat model"},
	{Model: "qwen2.5:3b", Kind: KindChat, SizeGB: 1.9, Note: "Alibaba, small and multilingual"},
	{Model: "qwen2.5:7b", Kind: KindChat, SizeGB: 4.7, Note: "Alibaba, strong all-rounder"},
	{Model: "qwen2.5:14b", Kind: KindChat, SizeGB: 9.0, Note: "Alibaba, noticeably more capable"},
	{Model: "qwen2.5:32b", Kind: KindChat, SizeGB: 20, Note: "Alibaba, large model for high-memory machines"},
	{Model: "qwen2.5-coder:7b", Kind: KindChat, SizeGB: 4.7, Note: "Alibaba, tuned for code"},
	{Model: "qwen2.5-coder:14b", Kind: KindChat, SizeGB: 9.0, Note: "Alibaba, larger code model"},
	{Model: "gemma2:2b", Kind: KindChat, SizeGB: 1.6, Note: "Google, small"},
	{Model: "gemma2:9b", Kind: KindChat, SizeGB: 5.4, Note: "Google, good quality for its size"},
	{Model: "gemma2:27b", Kind: KindChat, SizeGB: 16, Note: "Google, large"},
	{Model: "mistral:7b", Kind: KindChat, SizeGB: 4.1, Note: "Mistral AI, long-standing 7B"},
	{Model: "phi3:mini", Kind: KindChat, SizeGB: 2.2, Note: "Microsoft, small reasoning-oriented model"},
	{Model: "deepseek-r1:7b", Kind: KindChat, SizeGB: 4.7, Note: "DeepSeek, shows its reasoning before answering"},
	{Model: "deepseek-r1:14b", Kind: KindChat, SizeGB: 9.0, Note: "DeepSeek, larger reasoning model"},
	{Model: "llava:7b", Kind: KindChat, SizeGB: 4.7, Vision: true, Note: "understands images"},
	{Model: "llama3.2-vision:11b", Kind: KindChat, SizeGB: 7.8, Vision: true, Note: "Meta, understands images"},
	// Added for 16 GB machines: "good" up to about 7 GB, "tight" up to about 14 GB.
	{Model: "qwen3:0.6b", Kind: KindChat, SizeGB: 0.5, Note: "Alibaba, tiny, has a thinking mode"},
	{Model: "qwen3:1.7b", Kind: KindChat, SizeGB: 1.4, Note: "Alibaba, small with a thinking mode"},
	{Model: "gemma3:1b", Kind: KindChat, SizeGB: 0.8, Note: "Google, very small and fast"},
	{Model: "smollm2:1.7b", Kind: KindChat, SizeGB: 1.8, Note: "Hugging Face, small and efficient"},
	{Model: "qwen2.5-coder:3b", Kind: KindChat, SizeGB: 1.9, Note: "Alibaba, small code model"},
	{Model: "qwen3:4b", Kind: KindChat, SizeGB: 2.5, Note: "Alibaba, strong for its size"},
	{Model: "phi4-mini", Kind: KindChat, SizeGB: 2.5, Note: "Microsoft, 3.8B, good at reasoning and tools"},
	{Model: "gemma3:4b", Kind: KindChat, SizeGB: 3.3, Vision: true, Note: "Google, understands images, long context"},
	{Model: "qwen3-vl:4b", Kind: KindChat, SizeGB: 3.3, Vision: true, Note: "Alibaba, understands images"},
	{Model: "olmo2:7b", Kind: KindChat, SizeGB: 4.5, Note: "Ai2, fully open model"},
	{Model: "granite3.3:8b", Kind: KindChat, SizeGB: 4.9, Note: "IBM, business tasks and tool use"},
	{Model: "qwen3:8b", Kind: KindChat, SizeGB: 5.2, Note: "Alibaba, best all-rounder for 16 GB, has a thinking mode"},
	{Model: "deepseek-r1:8b", Kind: KindChat, SizeGB: 5.2, Note: "DeepSeek, reasoning model"},
	{Model: "qwen3-vl:8b", Kind: KindChat, SizeGB: 6.1, Vision: true, Note: "Alibaba, understands images, strong"},
	{Model: "mistral-nemo", Kind: KindChat, SizeGB: 7.1, Note: "Mistral AI and NVIDIA, 12B, long context"},
	{Model: "gemma3:12b", Kind: KindChat, SizeGB: 8.1, Vision: true, Note: "Google, understands images, high quality"},
	{Model: "deepseek-coder-v2:16b", Kind: KindChat, SizeGB: 8.9, Note: "DeepSeek, code model"},
	{Model: "phi4:14b", Kind: KindChat, SizeGB: 9.1, Note: "Microsoft, strong reasoning for its size"},
	{Model: "qwen3:14b", Kind: KindChat, SizeGB: 9.3, Note: "Alibaba, more capable, tight on 16 GB"},
	{Model: "gpt-oss:20b", Kind: KindChat, SizeGB: 14, Note: "OpenAI open-weight model, tight on 16 GB"},
	{Model: "mistral-small:24b", Kind: KindChat, SizeGB: 14, Note: "Mistral AI, high quality, tight on 16 GB"},
	{Model: "nomic-embed-text", Kind: KindEmbedding, SizeGB: 0.27, Note: "default for Crux embeddings (threads and knowledge)"},
	{Model: "mxbai-embed-large", Kind: KindEmbedding, SizeGB: 0.67, Note: "larger, more accurate embeddings"},
	{Model: "all-minilm", Kind: KindEmbedding, SizeGB: 0.05, Note: "very small embeddings"},
	{Model: "embeddinggemma", Kind: KindEmbedding, SizeGB: 0.6, Note: "Google, small and accurate embeddings"},
	{Model: "snowflake-arctic-embed", Kind: KindEmbedding, SizeGB: 0.67, Note: "Snowflake, retrieval-focused embeddings"},
	{Model: "bge-m3", Kind: KindEmbedding, SizeGB: 1.2, Note: "BAAI, multilingual embeddings"},
}

// fit compares a model's size with RAM. A model needs its size in memory plus room for the
// context and the operating system; "good" leaves at least as much free again.
func fit(i Info, sizeGB float64) string {
	if i.RAMBytes == 0 {
		return FitUnknown
	}
	gb := i.RAMGB()
	switch {
	case gb >= 2*sizeGB+2:
		return FitGood
	case gb >= sizeGB+2:
		return FitTight
	default:
		return FitTooBig
	}
}

// Catalog returns the built-in models with how well each fits this machine: chat models first,
// then embedding models, each group smallest first.
func Catalog(i Info) []CatalogEntry {
	out := make([]CatalogEntry, len(catalog))
	for n, e := range catalog {
		e.Fit = fit(i, e.SizeGB)
		out[n] = e
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Kind != out[b].Kind {
			return out[a].Kind == KindChat
		}
		return out[a].SizeGB < out[b].SizeGB
	})
	return out
}
