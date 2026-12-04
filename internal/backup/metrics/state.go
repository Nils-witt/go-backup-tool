package metrics

import "nilswitt.dev/go-backup-tool/internal/backup/status"

// stateCode is s's value in the *_state gauges: 0=idle, 1=running, 2=ok,
// 3=incomplete, 4=failed. ok is false for a state without a code, whose
// series is then left out rather than reported as a misleading 0. The codes
// are part of the metrics' contract (alert rules and dashboards compare
// against them), so never renumber one.
func stateCode(s status.RunState) (code float64, ok bool) {
	switch s {
	case status.StateIdle:
		return 0, true
	case status.StateRunning:
		return 1, true
	case status.StateOK:
		return 2, true
	case status.StateIncomplete:
		return 3, true
	case status.StateFailed:
		return 4, true
	default:
		return 0, false
	}
}
