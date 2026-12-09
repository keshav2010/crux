// Package knowledge learns facts about the user from conversations and brings the relevant
// ones back into context. Facts are scoped to the agent that learned them, and everything
// learned is viewable, editable and deletable (see docs/KNOWLEDGE.md).
package knowledge

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"crux/internal/agent"
	"crux/internal/fact"
	"crux/internal/ids"
	"crux/internal/store"
)

// Embedder turns text into a vector and names the model that produced it.
type Embedder interface {
	Embed(ctx context.Context, text string) (vector []float32, model string, err error)
}

// Candidate is a fact proposed by an Extractor.
type Candidate struct {
	Fact       string
	Confidence float64
	Replaces   string // ID of an existing fact this one updates, or ""
}

// Extractor proposes facts from one exchange. The default implementation asks the agent's
// model; tests use a scripted one.
type Extractor interface {
	Extract(ctx context.Context, ag agent.Agent, bd agent.Binding, related []fact.Fact, userMsg, reply string) ([]Candidate, error)
}

// Config tunes learning and retrieval.
type Config struct {
	Learn               bool    // learn facts automatically
	TopK                int     // facts brought into one context
	MinSimilarity       float64 // a fact must be at least this similar to the message to be retrieved
	DuplicateSimilarity float64 // a new fact this similar to an existing one is not stored again
	MinConfidence       float64 // proposals below this are dropped
	MaxPerTurn          int
	MaxFactChars        int
}

// DefaultConfig returns the defaults. Learning is on, as decided for v1; the user can review,
// edit and delete everything that was learned.
func DefaultConfig() Config {
	return Config{Learn: true, TopK: 8, MinSimilarity: 0.35, DuplicateSimilarity: 0.92, MinConfidence: 0.5, MaxPerTurn: 5, MaxFactChars: 300}
}

// Service stores, retrieves and learns facts.
type Service struct {
	Store     store.Store
	Embed     Embedder
	Extractor Extractor
	Cfg       Config
	Now       func() time.Time
}

// New returns a Service with the default configuration.
func New(st store.Store, e Embedder, x Extractor) *Service {
	return &Service{Store: st, Embed: e, Extractor: x, Cfg: DefaultConfig(), Now: func() time.Time { return time.Now().UTC() }}
}

// ErrEmpty is returned for a blank fact.
var ErrEmpty = errors.New("a fact cannot be empty")

// List returns an agent's facts, newest first.
func (s *Service) List(ctx context.Context, agentID string) ([]fact.Fact, error) {
	return s.Store.ListFacts(ctx, agentID)
}

// Add stores a fact the user stated explicitly ("remember this").
func (s *Service) Add(ctx context.Context, agentID, content string) (fact.Fact, error) {
	content = s.clean(content)
	if content == "" {
		return fact.Fact{}, ErrEmpty
	}
	now := s.Now()
	f := fact.Fact{
		ID: ids.New("fct"), Scope: fact.ScopeOf(agentID), AgentID: agentID, Content: content,
		Confidence: 1, Source: fact.SourceUser, CreatedAt: now, UpdatedAt: now,
	}
	s.embedInto(ctx, &f)
	return f, s.Store.UpsertFact(ctx, f)
}

// Edit changes a fact's text and re-embeds it.
func (s *Service) Edit(ctx context.Context, id, content string) (fact.Fact, error) {
	content = s.clean(content)
	if content == "" {
		return fact.Fact{}, ErrEmpty
	}
	f, err := s.Store.GetFact(ctx, id)
	if err != nil {
		return f, err
	}
	f.Content, f.UpdatedAt, f.Vector, f.VectorModel = content, s.Now(), nil, ""
	s.embedInto(ctx, &f)
	return f, s.Store.UpsertFact(ctx, f)
}

// Delete removes a fact.
func (s *Service) Delete(ctx context.Context, id string) error { return s.Store.DeleteFact(ctx, id) }

func (s *Service) clean(c string) string {
	c = strings.Join(strings.Fields(c), " ")
	if r := []rune(c); len(r) > s.Cfg.MaxFactChars {
		c = string(r[:s.Cfg.MaxFactChars])
	}
	return c
}

// embedInto sets the fact's vector. A fact whose embedding failed is still stored and listed;
// it just cannot be retrieved by similarity until it is edited.
func (s *Service) embedInto(ctx context.Context, f *fact.Fact) {
	if s.Embed == nil {
		return
	}
	if v, model, err := s.Embed.Embed(ctx, f.Content); err == nil {
		f.Vector, f.VectorModel = v, model
	}
}

// Retrieve returns the facts of one agent most relevant to a message vector. Without a vector
// (embedding unavailable) it returns the most recent facts instead.
func (s *Service) Retrieve(ctx context.Context, agentID string, vec []float32, model string) ([]fact.Fact, error) {
	facts, err := s.Store.ListFacts(ctx, agentID)
	if err != nil || len(facts) == 0 {
		return nil, err
	}
	if len(vec) == 0 {
		return facts[:min(len(facts), s.Cfg.TopK)], nil // ListFacts is newest first
	}
	type hit struct {
		f   fact.Fact
		sim float64
	}
	var hits []hit
	for _, f := range facts {
		if len(f.Vector) != len(vec) || f.VectorModel != model {
			continue
		}
		if sim := cosine(f.Vector, vec); sim >= s.Cfg.MinSimilarity {
			hits = append(hits, hit{f, sim})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].sim > hits[j].sim })
	out := make([]fact.Fact, 0, min(len(hits), s.Cfg.TopK))
	for i := 0; i < len(hits) && i < s.Cfg.TopK; i++ {
		out = append(out, hits[i].f)
	}
	return out, nil
}

// Learn proposes and stores facts from one finished exchange. It is meant to run in the
// background after the reply has been sent.
func (s *Service) Learn(ctx context.Context, ag agent.Agent, bd agent.Binding, messageID, userMsg, reply string) error {
	if !s.Cfg.Learn || s.Extractor == nil || !mentionsUser(userMsg) {
		return nil
	}
	var vec []float32
	var model string
	if s.Embed != nil {
		if v, m, err := s.Embed.Embed(ctx, userMsg); err == nil {
			vec, model = v, m
		}
	}
	related, err := s.Retrieve(ctx, ag.ID, vec, model)
	if err != nil {
		return err
	}
	if len(related) > 5 {
		related = related[:5]
	}
	cands, err := s.Extractor.Extract(ctx, ag, bd, related, userMsg, reply)
	if err != nil {
		return err
	}
	existing, err := s.Store.ListFacts(ctx, ag.ID)
	if err != nil {
		return err
	}
	stored := 0
	for _, c := range cands {
		if stored >= s.Cfg.MaxPerTurn {
			break
		}
		content := s.clean(c.Fact)
		if content == "" || c.Confidence < s.Cfg.MinConfidence {
			continue
		}
		nf := fact.Fact{
			ID: ids.New("fct"), Scope: fact.ScopeOf(ag.ID), AgentID: ag.ID, Content: content,
			SourceMessageID: messageID, Confidence: math.Min(c.Confidence, 1), Source: fact.SourceLearned,
			CreatedAt: s.Now(), UpdatedAt: s.Now(),
		}
		s.embedInto(ctx, &nf)

		// An update to something already known replaces it in place.
		if c.Replaces != "" {
			if old, err := s.Store.GetFact(ctx, c.Replaces); err == nil && old.AgentID == ag.ID {
				old.Content, old.Vector, old.VectorModel = nf.Content, nf.Vector, nf.VectorModel
				old.Confidence, old.UpdatedAt, old.SourceMessageID = nf.Confidence, nf.UpdatedAt, messageID
				if err := s.Store.UpsertFact(ctx, old); err != nil {
					return err
				}
				stored++
				continue
			}
		}
		// Do not store the same thing twice.
		if isDuplicate(existing, nf, s.Cfg.DuplicateSimilarity) {
			continue
		}
		if err := s.Store.UpsertFact(ctx, nf); err != nil {
			return err
		}
		existing = append(existing, nf)
		stored++
	}
	return nil
}

func isDuplicate(existing []fact.Fact, nf fact.Fact, threshold float64) bool {
	for _, e := range existing {
		if strings.EqualFold(e.Content, nf.Content) {
			return true
		}
		if len(e.Vector) > 0 && len(e.Vector) == len(nf.Vector) && e.VectorModel == nf.VectorModel &&
			cosine(e.Vector, nf.Vector) >= threshold {
			return true
		}
	}
	return false
}

// mentionsUser is a cheap filter that avoids an extraction call for messages that cannot
// contain a fact about the user, such as a plain question about the world.
func mentionsUser(msg string) bool {
	if utf8.RuneCountInString(msg) < 12 {
		return false
	}
	for _, w := range strings.FieldsFunc(strings.ToLower(msg), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r == '\'' || r == '’')
	}) {
		switch w {
		case "i", "i'm", "im", "i've", "ive", "i'd", "i'll", "my", "mine", "me", "we", "we're", "our", "ours", "i’m", "i’ve":
			return true
		}
	}
	return false
}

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
