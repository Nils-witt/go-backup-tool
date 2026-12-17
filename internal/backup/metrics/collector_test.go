package metrics

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"nilswitt.dev/go-backup-tool/internal/backup/status"
)

// base is 2026-01-01T00:00:00Z, 1767225600 as a Unix timestamp.
var base = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func testJobs() []status.JobSnapshot {
	return []status.JobSnapshot{
		{
			// Repeating, last run ok on one target and failed on the other.
			Name: "nightly", Kind: "backup", State: status.StateIncomplete,
			LastStart: base, LastEnd: base.Add(90 * time.Second), LastDuration: 90 * time.Second,
			LastSuccess: base.Add(-24 * time.Hour), NextRun: base.Add(24 * time.Hour),
			IntervalDuration: 24 * time.Hour, Size: "2.0 KiB", SizeBytes: 2048,
			Targets: []status.TargetSnapshot{
				{Server: "nas", Bucket: "b1", Kind: "local", State: status.StateOK},
				{Server: "sibling", Bucket: "b2", Kind: "remote", State: status.StateFailed, Error: "secret-bearing error text"},
			},
		},
		{
			// One-shot with a start-time, never run: only its state.
			Name: "once", Kind: "backup", State: status.StateIdle, NextRun: base.Add(time.Hour),
			Targets: []status.TargetSnapshot{{Server: "nas", Bucket: "b3", Kind: "local", State: status.StateIdle}},
		},
		{
			// Repeating, first run in flight: no end, duration, size or success yet.
			Name: "watch", Kind: "on-change", State: status.StateRunning,
			LastStart: base, IntervalDuration: time.Hour,
		},
		{
			// Repeating but disabled: no interval or next run, so it's
			// never overdue.
			Name: "paused", Kind: "backup", State: status.StateOK, Disabled: true,
			IntervalDuration: time.Hour,
		},
		{Name: "weird", Kind: "backup", State: "bogus"},
	}
}

func testReceivers() []status.ReceiverSnapshot {
	return []status.ReceiverSnapshot{
		{
			ID: "a", Kind: "backup", State: status.StateOK, LastSeen: base,
			StaleAfter: "1h0m0s", StaleAfterDuration: time.Hour, Stale: true,
		},
		{ID: "b", Kind: "directory", State: status.StateIdle},
	}
}

func TestCollector(t *testing.T) {
	t.Parallel()

	c := newCollector(Sources{
		Jobs:      testJobs,
		Receivers: testReceivers,
	})

	const expected = `
# HELP go_backup_tool_job_state Job state (0=idle, 1=running, 2=ok, 3=incomplete, 4=failed).
# TYPE go_backup_tool_job_state gauge
go_backup_tool_job_state{backup_job="nightly",kind="backup"} 3
go_backup_tool_job_state{backup_job="once",kind="backup"} 0
go_backup_tool_job_state{backup_job="watch",kind="on-change"} 1
go_backup_tool_job_state{backup_job="paused",kind="backup"} 2
# HELP go_backup_tool_job_enabled 1 when the job runs on its own schedule, 0 when it's disabled and runs only when started by hand.
# TYPE go_backup_tool_job_enabled gauge
go_backup_tool_job_enabled{backup_job="nightly"} 1
go_backup_tool_job_enabled{backup_job="once"} 1
go_backup_tool_job_enabled{backup_job="watch"} 1
go_backup_tool_job_enabled{backup_job="paused"} 0
go_backup_tool_job_enabled{backup_job="weird"} 1
# HELP go_backup_tool_job_last_start_timestamp_seconds When the job's most recent run started, as a Unix timestamp.
# TYPE go_backup_tool_job_last_start_timestamp_seconds gauge
go_backup_tool_job_last_start_timestamp_seconds{backup_job="nightly"} 1767225600
go_backup_tool_job_last_start_timestamp_seconds{backup_job="watch"} 1767225600
# HELP go_backup_tool_job_last_end_timestamp_seconds When the job's most recent finished run ended, as a Unix timestamp.
# TYPE go_backup_tool_job_last_end_timestamp_seconds gauge
go_backup_tool_job_last_end_timestamp_seconds{backup_job="nightly"} 1767225690
# HELP go_backup_tool_job_last_success_timestamp_seconds When the job's most recent ok run ended, as a Unix timestamp. Tracked since this process started; incomplete runs don't count.
# TYPE go_backup_tool_job_last_success_timestamp_seconds gauge
go_backup_tool_job_last_success_timestamp_seconds{backup_job="nightly"} 1767139200
# HELP go_backup_tool_job_last_duration_seconds How long the job's most recent finished run took.
# TYPE go_backup_tool_job_last_duration_seconds gauge
go_backup_tool_job_last_duration_seconds{backup_job="nightly"} 90
# HELP go_backup_tool_job_last_size_bytes Encrypted size of the job's most recent run that reached at least one target.
# TYPE go_backup_tool_job_last_size_bytes gauge
go_backup_tool_job_last_size_bytes{backup_job="nightly"} 2048
# HELP go_backup_tool_job_next_run_timestamp_seconds When the job's next run is scheduled, as a Unix timestamp. Only for repeating jobs that aren't disabled.
# TYPE go_backup_tool_job_next_run_timestamp_seconds gauge
go_backup_tool_job_next_run_timestamp_seconds{backup_job="nightly"} 1767312000
# HELP go_backup_tool_job_interval_seconds The job's interval. Only for repeating jobs that aren't disabled.
# TYPE go_backup_tool_job_interval_seconds gauge
go_backup_tool_job_interval_seconds{backup_job="nightly"} 86400
go_backup_tool_job_interval_seconds{backup_job="watch"} 3600
# HELP go_backup_tool_target_state Job target state (0=idle, 1=running, 2=ok, 3=incomplete, 4=failed).
# TYPE go_backup_tool_target_state gauge
go_backup_tool_target_state{backup_job="nightly",bucket="b1",kind="local",server="nas"} 2
go_backup_tool_target_state{backup_job="nightly",bucket="b2",kind="remote",server="sibling"} 4
go_backup_tool_target_state{backup_job="once",bucket="b3",kind="local",server="nas"} 0
# HELP go_backup_tool_receiver_state Receiver state (0=idle, 1=running, 2=ok, 3=incomplete, 4=failed).
# TYPE go_backup_tool_receiver_state gauge
go_backup_tool_receiver_state{kind="backup",receiver="a"} 2
go_backup_tool_receiver_state{kind="directory",receiver="b"} 0
# HELP go_backup_tool_receiver_last_received_timestamp_seconds When the receiver last handled an upload, as a Unix timestamp.
# TYPE go_backup_tool_receiver_last_received_timestamp_seconds gauge
go_backup_tool_receiver_last_received_timestamp_seconds{receiver="a"} 1767225600
# HELP go_backup_tool_receiver_stale 1 when the receiver's most recent file is older than its stale-after, else 0. Only for receivers with stale-after set.
# TYPE go_backup_tool_receiver_stale gauge
go_backup_tool_receiver_stale{receiver="a"} 1
# HELP go_backup_tool_receiver_stale_after_seconds The receiver's stale-after. Only for receivers with stale-after set.
# TYPE go_backup_tool_receiver_stale_after_seconds gauge
go_backup_tool_receiver_stale_after_seconds{receiver="a"} 3600
`

	if err := testutil.CollectAndCompare(c, strings.NewReader(expected)); err != nil {
		t.Error(err)
	}
}

func TestCollectorNilSources(t *testing.T) {
	t.Parallel()

	if n := testutil.CollectAndCount(newCollector(Sources{})); n != 0 {
		t.Errorf("CollectAndCount() = %d, want 0 without sources", n)
	}
}

func TestCollectorDropsRemovedJobs(t *testing.T) {
	t.Parallel()

	jobs := testJobs()
	c := newCollector(Sources{Jobs: func() []status.JobSnapshot { return jobs }})

	before := testutil.CollectAndCount(c, "go_backup_tool_job_state")

	jobs = jobs[1:]

	if after := testutil.CollectAndCount(c, "go_backup_tool_job_state"); after != before-1 {
		t.Errorf("job_state series after removing a job = %d, want %d", after, before-1)
	}
}

func TestCollectorInvalidLabelValue(t *testing.T) {
	t.Parallel()

	c := newCollector(Sources{Jobs: func() []status.JobSnapshot {
		return []status.JobSnapshot{{Name: "bad\xff", Kind: "backup", State: status.StateOK}}
	}})

	// An invalid label value must surface as a collection error, not a panic.
	if err := testutil.CollectAndCompare(c, strings.NewReader("")); err == nil {
		t.Error("CollectAndCompare() error = nil, want the invalid label value reported")
	}
}
