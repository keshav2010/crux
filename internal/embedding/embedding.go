// Package embedding turns text into vectors using the configured embedding model.
// Embeddings are required for the thread engine (see docs/CONVERSATIONS.md); the model is
// normally a small local one served by Ollama.
package embedding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"crux/internal/provider"
	"crux/internal/providers"
	"crux/internal/store"
)

const settingKey = "embedding"

// ErrNotConfigured means no embedding model has been set up.
var ErrNotConfigured = errors.New("no embedding model configured: run `crux embeddings setup`")

// Config names the provider and model used for embeddings.
type Config struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// ID is the "<provider>/<model>" label stored with vectors, so vectors from different
// models are never compared.
func (c Config) ID() string { return c.Provider + "/" + c.Model }

// Service embeds text with the configured model.
type Service struct {
	Store   store.Store
	Build   *providers.Builder
	Timeout time.Duration
}

// New returns a Service.
func New(st store.Store, b *providers.Builder) *Service {
	return &Service{Store: st, Build: b, Timeout: 15 * time.Second}
}

// Config returns the stored configuration, or ErrNotConfigured.
func (s *Service) Config(ctx context.Context) (Config, error) {
	var c Config
	v, err := s.Store.GetSetting(ctx, settingKey)
	if errors.Is(err, store.ErrNotFound) {
		return c, ErrNotConfigured
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal([]byte(v), &c); err != nil || c.Provider == "" || c.Model == "" {
		return c, ErrNotConfigured
	}
	return c, nil
}

// Save stores the configuration.
func (s *Service) Save(ctx context.Context, c Config) error {
	b, _ := json.Marshal(c)
	return s.Store.SetSetting(ctx, settingKey, string(b))
}

// embedder resolves the configured provider's Embedder.
func (s *Service) embedder(ctx context.Context, c Config) (provider.Embedder, error) {
	rp, err := s.Store.GetProvider(ctx, c.Provider)
	if err != nil {
		return nil, fmt.Errorf("embedding provider %q is not registered", c.Provider)
	}
	p, err := s.Build.New(rp)
	if err != nil {
		return nil, err
	}
	e, ok := p.(provider.Embedder)
	if !ok {
		return nil, fmt.Errorf("provider %q cannot create embeddings", c.Provider)
	}
	return e, nil
}

// Embed returns a unit-length vector for text and the ID of the model that made it.
func (s *Service) Embed(ctx context.Context, text string) ([]float32, string, error) {
	c, err := s.Config(ctx)
	if err != nil {
		return nil, "", err
	}
	e, err := s.embedder(ctx, c)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	vs, err := e.Embed(ctx, c.Model, []string{text})
	if err != nil {
		return nil, "", err
	}
	if len(vs) != 1 || len(vs[0]) == 0 {
		return nil, "", errors.New("the embedding model returned no vector")
	}
	return unit(vs[0]), c.ID(), nil
}

// Verify checks that c works by embedding a short text.
func (s *Service) Verify(ctx context.Context, c Config) error {
	e, err := s.embedder(ctx, c)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	vs, err := e.Embed(ctx, c.Model, []string{"hello"})
	if err != nil {
		return err
	}
	if len(vs) != 1 || len(vs[0]) == 0 {
		return errors.New("the embedding model returned no vector")
	}
	return nil
}

func unit(v []float32) []float32 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n == 0 {
		return v
	}
	n = math.Sqrt(n)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / n)
	}
	return out
}
