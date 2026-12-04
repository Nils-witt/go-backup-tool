package receiver

import (
	"log/slog"
	"testing"
	"time"

	"nilswitt.dev/go-backup-tool/internal/backup/config"
	"nilswitt.dev/go-backup-tool/internal/backup/status"
)

func TestAnnotateReceiverStaleness(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		staleAfter time.Duration
		expected   status.ReceiverSnapshot
	}{
		{name: "stale-after unset", expected: status.ReceiverSnapshot{ID: "a"}},
		{
			name:       "stale-after set, nothing received",
			staleAfter: time.Hour,
			expected:   status.ReceiverSnapshot{ID: "a", StaleAfter: "1h0m0s", StaleAfterDuration: time.Hour},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			snap := status.ReceiverSnapshot{ID: "a"}
			recv := config.ResolvedReceiver{ID: "a", Path: t.TempDir(), StaleAfter: tt.staleAfter}

			annotateReceiverStaleness(&snap, recv, slog.New(slog.DiscardHandler))

			if snap != tt.expected {
				t.Errorf("annotateReceiverStaleness() = %+v, want %+v", snap, tt.expected)
			}
		})
	}
}
