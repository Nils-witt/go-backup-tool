package config

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// fileMetrics is the config file's metrics: entry. Listen (e.g. ":9090" or
// "127.0.0.1:9090") is the address a Prometheus /metrics endpoint binds, on
// its own HTTP server, apart from the web UI. Unset (the default) turns
// metrics off. The endpoint has no auth of its own: it relies on network
// isolation, or a reverse proxy in front of it that adds auth.
type fileMetrics struct {
	Listen string `yaml:"listen"`
}

// MetricsSettings is the resolved metrics: entry. The zero value (Listen
// empty) disables the /metrics endpoint.
type MetricsSettings struct {
	// Listen is the host:port the metrics server binds; empty disables it.
	Listen string
}

// Enabled reports whether the /metrics endpoint is configured.
func (m MetricsSettings) Enabled() bool { return m.Listen != "" }

// resolveMetrics validates cfg (the config file's metrics: entry) against
// webUIListen (the resolved webui.listen, "" when the web UI is off) and
// resolves it into MetricsSettings. listen: must be a host:port with a
// numeric port, and must not bind the same address as the web UI, since the
// two run separate HTTP servers.
func resolveMetrics(cfg fileMetrics, webUIListen string) (MetricsSettings, error) {
	listen := strings.TrimSpace(cfg.Listen)
	if listen == "" {
		return MetricsSettings{}, nil
	}

	host, port, err := splitListen(listen)
	if err != nil {
		return MetricsSettings{}, fmt.Errorf("metrics.listen %q: %w", listen, err)
	}

	if webUIListen != "" && listenersClash(host, port, webUIListen) {
		return MetricsSettings{}, fmt.Errorf("metrics.listen %q clashes with webui.listen %q: the metrics endpoint needs its own address", listen, webUIListen)
	}

	return MetricsSettings{Listen: listen}, nil
}

// splitListen splits a listen address into its host and numeric port.
func splitListen(listen string) (host string, port uint64, err error) {
	host, portStr, err := net.SplitHostPort(listen)
	if err != nil {
		return "", 0, errors.New("must be host:port, e.g. \":9090\" or \"127.0.0.1:9090\"")
	}

	port, err = strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return "", 0, fmt.Errorf("port %q must be a number between 0 and 65535", portStr)
	}

	return host, port, nil
}

// listenersClash reports whether binding host:port would collide with
// other, another listen address: the same nonzero port on the same host,
// or on any host when either side binds every interface. An other that
// doesn't parse can't be compared and doesn't clash.
func listenersClash(host string, port uint64, other string) bool {
	otherHost, otherPort, err := splitListen(other)
	if err != nil || port == 0 || port != otherPort {
		return false
	}

	return host == otherHost || isWildcardHost(host) || isWildcardHost(otherHost)
}

// isWildcardHost reports whether host, a listen address's host part, binds
// every interface.
func isWildcardHost(host string) bool {
	return host == "" || host == "0.0.0.0" || host == "::"
}
