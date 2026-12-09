// Package daemon runs the long-lived Crux process: store, orchestrator and HTTP API.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"crux/internal/api"
	"crux/internal/config"
	"crux/internal/orchestrator"
	"crux/internal/providers"
	"crux/internal/secrets"
	"crux/internal/store/sqlite"
)

// Run starts the daemon and blocks until it is stopped by a signal or POST /v1/shutdown.
func Run(ctx context.Context, p config.Paths, version string) error {
	token, err := config.EnsureToken(p)
	if err != nil {
		return err
	}
	st, err := sqlite.Open(p.DB)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	addr := config.Addr()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s (is the daemon already running?): %w", addr, err)
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	orch := orchestrator.New(st, providers.NewBuilder(secrets.Keyring{}))
	if err := orch.Sched.Recover(ctx); err != nil { // Runs a previous daemon left unfinished
		return fmt.Errorf("recover runs: %w", err)
	}
	go orch.Router.Run(ctx)

	srv := &api.Server{
		Orch:     orch,
		Store:    st,
		Token:    token,
		Version:  version,
		Shutdown: stop,
	}
	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}

	if err := config.WriteDaemonInfo(p, config.DaemonInfo{Addr: ln.Addr().String(), PID: os.Getpid()}); err != nil {
		return err
	}
	defer config.RemoveDaemonInfo(p)

	slog.Info("crux daemon listening", "addr", ln.Addr().String(), "version", version)
	errc := make(chan error, 1)
	go func() { errc <- httpSrv.Serve(ln) }()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	slog.Info("crux daemon shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = httpSrv.Shutdown(shutdownCtx)
	done := make(chan struct{})
	go func() { orch.Wait(); close(done) }()
	select { // let in-flight summaries finish, but do not hang on a stuck model
	case <-done:
	case <-shutdownCtx.Done():
	}
	return err
}
