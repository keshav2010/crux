// Package hardware detects what the machine can run, to suggest local models.
// Detection is deliberately simple: system RAM only. GPUs are not detected, so
// suggestions are rough guidance, not a guarantee.
package hardware

// Info describes the machine the daemon runs on.
type Info struct {
	RAMBytes uint64 `json:"ram_bytes"` // 0 when unknown
}

// RAMGB returns RAM in gibibytes.
func (i Info) RAMGB() float64 { return float64(i.RAMBytes) / (1 << 30) }

// Suggestion is a model worth trying on this machine.
type Suggestion struct {
	Model string `json:"model"`
	Note  string `json:"note"`
}

// Suggest returns Ollama models that should fit in memory, smallest first.
// A 4-bit model needs roughly 0.7 GB per billion parameters plus headroom for the
// context and the operating system, so the tiers below leave about half the RAM free.
func Suggest(i Info) []Suggestion {
	if i.RAMBytes == 0 {
		return []Suggestion{{Model: "llama3.2:3b", Note: "RAM could not be detected; a small model is a safe start"}}
	}
	gb := i.RAMGB()
	tiers := []struct {
		minGB float64
		model string
		note  string
	}{
		{0, "llama3.2:1b", "tiny and fast; fits almost anywhere"},
		{6, "llama3.2:3b", "good small all-rounder"},
		{12, "llama3.1:8b", "stronger general model"},
		{24, "qwen2.5:14b", "noticeably more capable; needs plenty of memory"},
		{48, "qwen2.5:32b", "large model for high-memory machines"},
	}
	var out []Suggestion
	for _, t := range tiers {
		if gb >= t.minGB {
			out = append(out, Suggestion{Model: t.model, Note: t.note})
		}
	}
	// Show only the best two so the answer stays short.
	if len(out) > 2 {
		out = out[len(out)-2:]
	}
	return out
}
