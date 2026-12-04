package metrics

import (
	"bytes"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"

	"nilswitt.dev/go-backup-tool/internal/backup/status"
)

func TestNewRegistry(t *testing.T) {
	t.Parallel()

	reg := NewRegistry(Sources{Jobs: testJobs, Receivers: testReceivers})

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather() error = %v", err)
	}

	names := map[string]bool{}
	for _, f := range families {
		names[f.GetName()] = true
	}

	for _, want := range []string{
		"go_backup_tool_build_info",
		"go_backup_tool_job_state",
		"go_backup_tool_receiver_state",
		"go_goroutines",
	} {
		if !names[want] {
			t.Errorf("Gather() has no %s", want)
		}
	}
}

func TestServer(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	log := slog.New(slog.NewTextHandler(&logs, nil))
	reg := NewRegistry(Sources{Jobs: func() []status.JobSnapshot { return testJobs()[:1] }})

	srv, err := Start(t.Context(), "127.0.0.1:0", reg, log)
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	base := "http://" + srv.Addr()

	tests := []struct {
		name     string
		method   string
		path     string
		expected int
		body     string
	}{
		{name: "metrics", method: http.MethodGet, path: "/metrics", expected: http.StatusOK, body: `go_backup_tool_job_state{backup_job="nightly",kind="backup"} 3`},
		{name: "head metrics", method: http.MethodHead, path: "/metrics", expected: http.StatusOK},
		{name: "post metrics", method: http.MethodPost, path: "/metrics", expected: http.StatusMethodNotAllowed},
		{name: "root", method: http.MethodGet, path: "/", expected: http.StatusNotFound},
		{name: "api", method: http.MethodGet, path: "/api/status", expected: http.StatusNotFound},
	}

	for _, tt := range tests {
		code, body := request(t, tt.method, base+tt.path)
		if code != tt.expected {
			t.Errorf("%s %s = %d, want %d", tt.method, tt.path, code, tt.expected)
		}

		if tt.body != "" && !strings.Contains(body, tt.body) {
			t.Errorf("%s %s body has no %q:\n%s", tt.method, tt.path, tt.body, body)
		}
	}

	if strings.Contains(logs.String(), "without auth") {
		t.Errorf("loopback listener logged the no-auth warning:\n%s", logs.String())
	}

	srv.Shutdown()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/metrics", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	if resp, err := http.DefaultClient.Do(req); err == nil {
		_ = resp.Body.Close()

		t.Error("GET /metrics after Shutdown succeeded, want a connection error")
	}
}

func TestStartListenError(t *testing.T) {
	t.Parallel()

	if _, err := Start(t.Context(), "127.0.0.1:bogus", NewRegistry(Sources{}), slog.New(slog.DiscardHandler)); err == nil {
		t.Error("Start() error = nil, want a listen error")
	}
}

func TestLoopbackOnly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		addr     net.Addr
		expected bool
	}{
		{name: "ipv4 loopback", addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}, expected: true},
		{name: "ipv6 loopback", addr: &net.TCPAddr{IP: net.IPv6loopback}, expected: true},
		{name: "ipv4 wildcard", addr: &net.TCPAddr{IP: net.IPv4zero}},
		{name: "ipv6 wildcard", addr: &net.TCPAddr{IP: net.IPv6unspecified}},
		{name: "lan address", addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1)}},
		{name: "not tcp", addr: &net.UnixAddr{Name: "/tmp/sock", Net: "unix"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := loopbackOnly(tt.addr); got != tt.expected {
				t.Errorf("loopbackOnly(%v) = %v, want %v", tt.addr, got, tt.expected)
			}
		})
	}
}

// request sends method to url and returns the status code and body.
func request(t *testing.T, method, url string) (code int, body string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}

	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading %s %s: %v", method, url, err)
	}

	return resp.StatusCode, string(data)
}
