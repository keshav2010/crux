// Package thread is the thread engine: it decides, for every user message, whether it
// continues an existing thread, starts a new one, or joins several (see docs/CONVERSATIONS.md).
//
// The decision uses rules and embedding similarity only. No LLM is involved, so the added
// latency is one embedding call. Every decision is logged with its candidates and scores.
package thread

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"crux/internal/conversation"
	"crux/internal/ids"
	"crux/internal/store"
)

// Embedder turns text into a vector and names the model that produced it.
type Embedder interface {
	Embed(ctx context.Context, text string) (vector []float32, model string, err error)
}

// Config holds the tunable thresholds. The defaults are starting points to be tuned
// against the chosen embedding model (see docs/CONVERSATIONS.md, Open).
type Config struct {
	ContinueThreshold float64       // a thread must score at least this to be continued
	JoinThreshold     float64       // threads must score at least this to be joined
	JoinMargin        float64       // joined threads must be within this score of the best
	MaxTimePenalty    float64       // largest score reduction for an idle thread
	TimeGapFull       time.Duration // idle time at which the full penalty applies
	ShortMessageWords int           // messages this short continue the latest thread
	Candidates        int           // how many recent threads are considered
	VectorBlend       float64       // weight of a new message in a thread's running vector
	MaxJoinParents    int
}

// DefaultConfig returns the default thresholds.
func DefaultConfig() Config {
	return Config{
		ContinueThreshold: 0.55,
		JoinThreshold:     0.60,
		JoinMargin:        0.05,
		MaxTimePenalty:    0.15,
		TimeGapFull:       72 * time.Hour,
		ShortMessageWords: 3,
		Candidates:        20,
		VectorBlend:       0.3,
		MaxJoinParents:    3,
	}
}

// Engine attaches messages to threads.
type Engine struct {
	Store store.Store
	Embed Embedder // may be nil: decisions are then degraded
	Cfg   Config
	Now   func() time.Time
}

// New returns an engine with the default configuration.
func New(st store.Store, e Embedder) *Engine {
	return &Engine{Store: st, Embed: e, Cfg: DefaultConfig(), Now: func() time.Time { return time.Now().UTC() }}
}

// Result is where a message was attached.
type Result struct {
	ThreadID string
	// ParentMessageID is the previous message in the thread, or "" for a new or joined thread.
	ParentMessageID string
	Decision        conversation.AttachDecision
	// Vector and VectorModel are the message embedding, or nil when embedding was unavailable.
	// Callers reuse it (for knowledge retrieval) instead of embedding the message again.
	Vector      []float32
	VectorModel string
}

// maxEmbedChars bounds how much of a long message is embedded.
const maxEmbedChars = 2000

// Attach decides where the message belongs, updates the thread graph and logs the decision.
// It must be called before the message is stored, with the ID the message will have.
func (e *Engine) Attach(ctx context.Context, agentID, messageID, text string) (*Result, error) {
	now := e.Now()
	threads, err := e.Store.ListThreads(ctx, agentID, e.Cfg.Candidates)
	if err != nil {
		return nil, err
	}
	d := conversation.AttachDecision{ID: ids.New("att"), MessageID: messageID, AgentID: agentID, CreatedAt: now}

	var vec []float32
	var model string
	var embErr error
	if e.Embed == nil {
		embErr = fmt.Errorf("no embedder")
	} else {
		in := text
		if r := []rune(in); len(r) > maxEmbedChars {
			in = string(r[:maxEmbedChars])
		}
		vec, model, embErr = e.Embed.Embed(ctx, in)
	}

	switch {
	case embErr != nil:
		// Without embeddings, keep the conversation going in the latest thread rather than failing.
		d.Degraded, d.Reason = true, "embedding unavailable: "+embErr.Error()
		return e.finish(ctx, d, threads, nil, "", pickLatest(threads), nil)

	case len(threads) > 0 && wordCount(text) <= e.Cfg.ShortMessageWords:
		d.Reason = "short message continues the latest thread"
		return e.finish(ctx, d, threads, nil, "", pickLatest(threads), nil)
	}

	cands := e.score(threads, vec, model, now)
	d.Candidates = make([]conversation.Candidate, len(cands))
	for i, c := range cands {
		d.Candidates[i] = conversation.Candidate{ThreadID: c.t.ID, Similarity: round(c.sim), Score: round(c.score)}
	}

	if len(cands) > 0 {
		best := cands[0]
		var strong []scored
		for _, c := range cands {
			if c.score >= e.Cfg.JoinThreshold && best.score-c.score <= e.Cfg.JoinMargin {
				strong = append(strong, c)
			}
		}
		if len(strong) > e.Cfg.MaxJoinParents {
			strong = strong[:e.Cfg.MaxJoinParents]
		}
		switch {
		case len(strong) >= 2:
			d.Reason = "several threads match strongly"
			return e.finish(ctx, d, threads, vec, model, nil, strong)
		case best.score >= e.Cfg.ContinueThreshold:
			d.Reason = "one thread is clearly the best match"
			bt := best.t
			return e.finish(ctx, d, threads, vec, model, &bt, nil)
		}
	}
	d.Reason = "no thread is similar enough"
	return e.finish(ctx, d, threads, vec, model, nil, nil)
}

// finish applies the chosen outcome: continue cont, join the parents, or (both nil) start.
func (e *Engine) finish(ctx context.Context, d conversation.AttachDecision, _ []conversation.Thread,
	vec []float32, model string, cont *conversation.Thread, parents []scored) (*Result, error) {
	now := d.CreatedAt
	res := &Result{}
	switch {
	case cont != nil:
		d.Outcome, d.ThreadID = conversation.OutcomeContinue, cont.ID
		newVec, newModel := cont.Vector, cont.VectorModel
		if vec != nil && len(cont.Vector) == len(vec) && cont.VectorModel == model {
			newVec = blend(cont.Vector, vec, e.Cfg.VectorBlend)
			newModel = model
		} else if vec != nil && len(cont.Vector) == 0 {
			newVec, newModel = vec, model
		}
		if err := e.Store.TouchThread(ctx, cont.ID, newVec, newModel, now); err != nil {
			return nil, err
		}
		if last, err := e.Store.LastThreadMessage(ctx, cont.ID); err == nil {
			res.ParentMessageID = last.ID
		}

	case len(parents) >= 2:
		d.Outcome = conversation.OutcomeJoin
		t := conversation.Thread{ID: ids.New("thr"), AgentID: d.AgentID, CreatedAt: now, LastActiveAt: now, MsgCount: 1, VectorModel: model}
		sum := make([]float32, len(vec))
		copy(sum, vec)
		for _, p := range parents {
			t.Parents = append(t.Parents, p.t.ID)
			d.Parents = append(d.Parents, p.t.ID)
			for i := range sum {
				if i < len(p.t.Vector) {
					sum[i] += p.t.Vector[i]
				}
			}
		}
		t.Vector = normalize(sum)
		if err := e.Store.CreateThread(ctx, t); err != nil {
			return nil, err
		}
		d.ThreadID = t.ID

	default:
		d.Outcome = conversation.OutcomeStart
		t := conversation.Thread{ID: ids.New("thr"), AgentID: d.AgentID, CreatedAt: now, LastActiveAt: now, MsgCount: 1}
		if vec != nil {
			t.Vector, t.VectorModel = normalize(append([]float32(nil), vec...)), model
		}
		if err := e.Store.CreateThread(ctx, t); err != nil {
			return nil, err
		}
		d.ThreadID = t.ID
	}
	if err := e.Store.AppendAttach(ctx, d); err != nil {
		return nil, err
	}
	res.ThreadID, res.Decision = d.ThreadID, d
	if vec != nil {
		res.Vector, res.VectorModel = normalize(append([]float32(nil), vec...)), model
	}
	return res, nil
}

type scored struct {
	t     conversation.Thread
	sim   float64
	score float64
}

// score ranks the candidate threads for a message vector, best first. Threads without a
// vector from the same embedding model cannot be compared and are left out.
func (e *Engine) score(threads []conversation.Thread, vec []float32, model string, now time.Time) []scored {
	var out []scored
	for _, t := range threads {
		if len(t.Vector) == 0 || t.VectorModel != model || len(t.Vector) != len(vec) {
			continue
		}
		sim := cosine(t.Vector, vec)
		penalty := 0.0
		if e.Cfg.TimeGapFull > 0 {
			frac := float64(now.Sub(t.LastActiveAt)) / float64(e.Cfg.TimeGapFull)
			penalty = e.Cfg.MaxTimePenalty * math.Max(0, math.Min(1, frac))
		}
		out = append(out, scored{t: t, sim: sim, score: sim - penalty})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	return out
}

func pickLatest(threads []conversation.Thread) *conversation.Thread {
	if len(threads) == 0 {
		return nil
	}
	t := threads[0] // ListThreads returns the most recently active first
	return &t
}

func wordCount(s string) int { return len(strings.Fields(s)) }

func round(f float64) float64 { return math.Round(f*1000) / 1000 }

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func normalize(v []float32) []float32 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n == 0 {
		return v
	}
	n = math.Sqrt(n)
	for i := range v {
		v[i] = float32(float64(v[i]) / n)
	}
	return v
}

// blend returns a normalised mix of the thread's running vector and a new message vector.
func blend(old, msg []float32, alpha float64) []float32 {
	a := normalize(append([]float32(nil), old...))
	b := normalize(append([]float32(nil), msg...))
	out := make([]float32, len(a))
	for i := range out {
		out[i] = float32((1-alpha)*float64(a[i]) + alpha*float64(b[i]))
	}
	return normalize(out)
}
