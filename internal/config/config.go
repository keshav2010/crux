// Package config resolves where Crux keeps its data and how clients find the daemon.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultAddr is where the daemon listens unless CRUX_ADDR overrides it. Localhost only.
const DefaultAddr = "127.0.0.1:2789"

// Paths are the files Crux uses. All live under Home.
type Paths struct {
	Home       string
	DB         string
	Token      string
	DaemonFile string
	LogFile    string
}

// Load returns the paths, creating the home directory if needed.
// Home is $CRUX_HOME, or ~/.crux.
func Load() (Paths, error) {
	home := os.Getenv("CRUX_HOME")
	if home == "" {
		u, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, fmt.Errorf("find home directory: %w", err)
		}
		home = filepath.Join(u, ".crux")
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return Paths{}, err
	}
	return Paths{
		Home:       home,
		DB:         filepath.Join(home, "crux.db"),
		Token:      filepath.Join(home, "token"),
		DaemonFile: filepath.Join(home, "daemon.json"),
		LogFile:    filepath.Join(home, "daemon.log"),
	}, nil
}

// Addr returns the daemon listen address.
func Addr() string {
	if a := os.Getenv("CRUX_ADDR"); a != "" {
		return a
	}
	return DefaultAddr
}

// EnsureToken returns the local API token, creating it on first use.
func EnsureToken(p Paths) (string, error) {
	if b, err := os.ReadFile(p.Token); err == nil {
		if t := strings.TrimSpace(string(b)); t != "" {
			return t, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw)
	if err := os.WriteFile(p.Token, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

// DaemonInfo is written by a running daemon so clients can find it.
type DaemonInfo struct {
	Addr string `json:"addr"`
	PID  int    `json:"pid"`
}

func WriteDaemonInfo(p Paths, d DaemonInfo) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return os.WriteFile(p.DaemonFile, b, 0o600)
}

func ReadDaemonInfo(p Paths) (DaemonInfo, error) {
	var d DaemonInfo
	b, err := os.ReadFile(p.DaemonFile)
	if err != nil {
		return d, err
	}
	return d, json.Unmarshal(b, &d)
}

func RemoveDaemonInfo(p Paths) { _ = os.Remove(p.DaemonFile) }
