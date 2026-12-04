package config

import (
	"bytes"
	"strings"
	"testing"
)

func TestResolveMetrics(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		listen      string
		webUIListen string
		expected    MetricsSettings
		wantErr     string
	}{
		{name: "unset disables"},
		{name: "blank disables", listen: "  "},
		{name: "port only", listen: ":9090", expected: MetricsSettings{Listen: ":9090"}},
		{name: "loopback trimmed", listen: " 127.0.0.1:9090 ", expected: MetricsSettings{Listen: "127.0.0.1:9090"}},
		{name: "ipv6", listen: "[::1]:9090", expected: MetricsSettings{Listen: "[::1]:9090"}},
		{name: "hostname", listen: "localhost:9090", expected: MetricsSettings{Listen: "localhost:9090"}},
		{name: "missing port", listen: "127.0.0.1", wantErr: "must be host:port"},
		{name: "empty port", listen: "127.0.0.1:", wantErr: "must be a number"},
		{name: "named port", listen: ":http", wantErr: "must be a number"},
		{name: "port out of range", listen: ":70000", wantErr: "must be a number"},
		{name: "same as webui", listen: ":8080", webUIListen: ":8080", wantErr: "clashes with webui.listen"},
		{name: "wildcard clashes with webui host", listen: ":8080", webUIListen: "127.0.0.1:8080", wantErr: "clashes"},
		{name: "host clashes with webui wildcard", listen: "127.0.0.1:8080", webUIListen: "0.0.0.0:8080", wantErr: "clashes"},
		{name: "same port other host", listen: "127.0.0.1:8080", webUIListen: "192.0.2.1:8080", expected: MetricsSettings{Listen: "127.0.0.1:8080"}},
		{name: "other port", listen: ":9090", webUIListen: ":8080", expected: MetricsSettings{Listen: ":9090"}},
		{name: "both ephemeral", listen: ":0", webUIListen: ":0", expected: MetricsSettings{Listen: ":0"}},
		{name: "webui off", listen: ":8080", expected: MetricsSettings{Listen: ":8080"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := resolveMetrics(fileMetrics{Listen: tt.listen}, tt.webUIListen)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("resolveMetrics() error = %v, want one containing %q", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("resolveMetrics() error = %v", err)
			}

			if got != tt.expected {
				t.Errorf("resolveMetrics() = %+v, want %+v", got, tt.expected)
			}

			if got.Enabled() != (tt.expected.Listen != "") {
				t.Errorf("Enabled() = %v, want %v", got.Enabled(), tt.expected.Listen != "")
			}
		})
	}
}

func TestParseFlagsMetrics(t *testing.T) {
	t.Parallel()

	const base = `
servers:
  - name: s
    type: local
    path: /mnt/backups

commands:
  - id: job-test
    cmd: "echo hi"

jobs:
  - name: test
    files: [{command: job-test}]
    targets: [{server: s, bucket: b}]
    recipients: [me@example.com]
`

	tests := []struct {
		name     string
		yaml     string
		expected string
		wantErr  string
	}{
		{name: "unset", yaml: base},
		{name: "set", yaml: "metrics:\n  listen: \":9090\"\n" + base, expected: ":9090"},
		{name: "invalid", yaml: "metrics:\n  listen: \"9090\"\n" + base, wantErr: "metrics.listen"},
		{
			name:    "clash with webui",
			yaml:    "webui:\n  enabled: true\n  listen: \":8080\"\nmetrics:\n  listen: \":8080\"\n" + base,
			wantErr: "clashes with webui.listen",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rc, err := ParseFlags([]string{"-config", writeConfigFile(t, tt.yaml)}, &bytes.Buffer{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseFlags() error = %v, want one containing %q", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("ParseFlags() error = %v", err)
			}

			if rc.Metrics.Listen != tt.expected {
				t.Errorf("rc.Metrics.Listen = %q, want %q", rc.Metrics.Listen, tt.expected)
			}
		})
	}
}
