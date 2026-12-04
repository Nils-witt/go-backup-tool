package metrics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"nilswitt.dev/go-backup-tool/internal/version"
)

const (
	// maxScrapesInFlight caps concurrent scrapes; more get a 503. The
	// endpoint has no auth, so this bounds what anyone who can reach it
	// can make the process do.
	maxScrapesInFlight = 4

	// scrapeTimeout bounds one scrape; a slower one gets a 503.
	scrapeTimeout = 10 * time.Second

	// shutdownTimeout bounds how long Shutdown waits for scrapes in flight.
	shutdownTimeout = 5 * time.Second
)

// NewRegistry returns a registry, separate from client_golang's global
// default one, holding the job/target/receiver collector reading src, the
// Go runtime and process collectors, and go_backup_tool_build_info.
func NewRegistry(src Sources) *prometheus.Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		newCollector(src),
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		newBuildInfo(),
	)

	return reg
}

// newBuildInfo is go_backup_tool_build_info: always 1, with the binary's
// version, commit and Go version as labels.
func newBuildInfo() prometheus.Gauge {
	g := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "build_info",
		Help:      "Always 1; its labels describe the running binary.",
		ConstLabels: prometheus.Labels{
			"version":   version.Version,
			"commit":    version.Commit,
			"goversion": runtime.Version(),
		},
	})
	g.Set(1)

	return g
}

// Server is the HTTP server behind metrics.listen, serving only
// GET /metrics. Stop it with Shutdown.
type Server struct {
	http *http.Server
	done chan struct{}
	addr string // the listener's actual bound address, e.g. resolved from ":0"
}

// Start binds listen and serves reg's metrics on GET /metrics there, in the
// background; every other path is a 404. It logs a warning when the
// listener accepts connections from beyond this machine, since the endpoint
// has no auth. A failure to bind is returned.
func Start(ctx context.Context, listen string, reg prometheus.Gatherer, log *slog.Logger) (*Server, error) {
	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "tcp", listen)
	if err != nil {
		return nil, fmt.Errorf("metrics: listening on %q: %w", listen, err)
	}

	if !loopbackOnly(ln.Addr()) {
		log.Warn("metrics: serving /metrics without auth beyond loopback: anyone who can reach this address can read job, target and receiver names and states; restrict it by network or put an authenticating reverse proxy in front (see README, \"Prometheus metrics\")",
			"addr", ln.Addr().String())
	}

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		ErrorLog:            errorLog{log: log},
		ErrorHandling:       promhttp.ContinueOnError,
		MaxRequestsInFlight: maxScrapesInFlight,
		Timeout:             scrapeTimeout,
	}))

	srv := &Server{
		http: &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    16 << 10,
		},
		done: make(chan struct{}),
		addr: ln.Addr().String(),
	}

	go func() {
		defer close(srv.done)

		if err := srv.http.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics: serving", "err", err)
		}
	}()

	log.Info("metrics listening", "addr", srv.addr)

	return srv, nil
}

// Addr is the address the server is bound to.
func (s *Server) Addr() string { return s.addr }

// Shutdown gracefully stops the server, waiting for it to finish.
func (s *Server) Shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	_ = s.http.Shutdown(ctx)

	<-s.done
}

// loopbackOnly reports whether addr, a bound listener's address, only
// accepts connections from this machine. A wildcard address (":9090",
// "0.0.0.0", "::") accepts them from anywhere.
func loopbackOnly(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return ok && tcp.IP.IsLoopback()
}

// errorLog routes promhttp's collection and encoding errors to slog.
type errorLog struct {
	log *slog.Logger
}

// Println implements promhttp.Logger.
func (l errorLog) Println(v ...any) {
	l.log.Error("metrics: serving /metrics", "err", fmt.Sprint(v...))
}
