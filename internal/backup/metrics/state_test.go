package metrics

import (
	"testing"

	"nilswitt.dev/go-backup-tool/internal/backup/status"
)

func TestStateCode(t *testing.T) {
	t.Parallel()

	// Every status.RunState constant, with the code alert rules and
	// dashboards rely on. The exhaustive linter flags stateCode when a new
	// constant is added; add it here too.
	tests := []struct {
		state    status.RunState
		expected float64
	}{
		{state: status.StateIdle, expected: 0},
		{state: status.StateRunning, expected: 1},
		{state: status.StateOK, expected: 2},
		{state: status.StateIncomplete, expected: 3},
		{state: status.StateFailed, expected: 4},
	}

	for _, tt := range tests {
		t.Run(string(tt.state), func(t *testing.T) {
			t.Parallel()

			got, ok := stateCode(tt.state)
			if !ok || got != tt.expected {
				t.Errorf("stateCode(%q) = %v, %v; want %v, true", tt.state, got, ok, tt.expected)
			}
		})
	}

	t.Run("unknown", func(t *testing.T) {
		t.Parallel()

		if got, ok := stateCode("bogus"); ok {
			t.Errorf("stateCode(\"bogus\") = %v, true; want ok false", got)
		}
	})
}
