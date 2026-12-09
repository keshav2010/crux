// Package secrets stores credentials in the operating system's keychain.
// Keys are never written to config files or logs.
package secrets

import (
	"errors"
	"sync"

	"github.com/zalando/go-keyring"
)

const service = "crux"

// ErrNotFound means no secret is stored under the key.
var ErrNotFound = errors.New("secret not found")

// Store holds named secrets.
type Store interface {
	Get(key string) (string, error)
	Set(key, value string) error
	Delete(key string) error
}

// ProviderKey is the keychain entry name for a provider's API key.
func ProviderKey(provider string) string { return "provider:" + provider }

// Keyring is a Store backed by the OS keychain (Windows Credential Manager, macOS Keychain,
// or the Secret Service on Linux).
type Keyring struct{}

func (Keyring) Get(key string) (string, error) {
	v, err := keyring.Get(service, key)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrNotFound
	}
	return v, err
}

func (Keyring) Set(key, value string) error { return keyring.Set(service, key, value) }

func (Keyring) Delete(key string) error {
	err := keyring.Delete(service, key)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// Memory is an in-memory Store for tests.
type Memory struct {
	mu sync.Mutex
	m  map[string]string
}

func NewMemory() *Memory { return &Memory{m: map[string]string{}} }

func (s *Memory) Get(key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (s *Memory) Set(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[key] = value
	return nil
}

func (s *Memory) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, key)
	return nil
}
