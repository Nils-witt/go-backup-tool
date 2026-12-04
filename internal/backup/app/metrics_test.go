package app

import (
	"context"
	"log/slog"
	"net"
	"testing"
	"time"

	"nilswitt.dev/go-backup-tool/internal/backup/config"
	"nilswitt.dev/go-backup-tool/internal/backup/metrics"
)

func TestStartMetricsIfConfigured(t *testing.T) {
	t.Parallel()

	log := slog.New(slog.DiscardHandler)

	srv, err := startMetricsIfConfigured(t.Context(), &config.RunConfig{}, metrics.Sources{}, log)
	if srv != nil || err != nil {
		t.Errorf("metrics off: startMetricsIfConfigured() = %v, %v; want nil, nil", srv, err)
	}

	rc := &config.RunConfig{Metrics: config.MetricsSettings{Listen: "127.0.0.1:0"}}

	srv, err = startMetricsIfConfigured(t.Context(), rc, metrics.Sources{}, log)
	if err != nil || srv == nil {
		t.Fatalf("metrics on: startMetricsIfConfigured() = %v, %v; want a server", srv, err)
	}

	srv.Shutdown()

	rc.Metrics.Listen = "127.0.0.1:bogus"
	if _, err := startMetricsIfConfigured(t.Context(), rc, metrics.Sources{}, log); err == nil {
		t.Error("bad listen: startMetricsIfConfigured() error = nil, want one")
	}
}

func TestServeUntilDone(t *testing.T) {
	t.Parallel()

	// Nothing to serve: returns without waiting for ctx.
	serveUntilDone(t.Context(), nil, nil)

	srv, err := metrics.Start(t.Context(), "127.0.0.1:0", metrics.NewRegistry(metrics.Sources{}), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("metrics.Start() error = %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		serveUntilDone(ctx, nil, srv)
	}()

	select {
	case <-done:
		t.Fatal("serveUntilDone() returned before ctx was done")
	case <-time.After(50 * time.Millisecond):
	}

	cancel()
	<-done

	var d net.Dialer
	if conn, err := d.DialContext(t.Context(), "tcp", srv.Addr()); err == nil {
		_ = conn.Close()

		t.Error("metrics server still accepts connections after serveUntilDone returned")
	}
}
