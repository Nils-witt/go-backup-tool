package status

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"nilswitt.dev/go-backup-tool/internal/backup/config"
)

func newTestStore() (*Store, *config.Config) {
	cfg := &config.Config{
		Name:     "test",
		Interval: time.Minute,
		Targets: []config.Target{
			{ServerName: "sibling", Bucket: "b1", Kind: config.ServerKindRemote},
			{ServerName: "nas", Bucket: "b2", Kind: config.ServerKindLocal},
		},
	}

	return NewStore([]*config.Config{cfg}), cfg
}

func TestFormatBytes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{1, "1 B"},
		{1023, "1023 B"},
		{1024, "1.0 KiB"},
		{1536, "1.5 KiB"},
		{1024 * 1024, "1.0 MiB"},
		{1024 * 1024 * 1024, "1.0 GiB"},
	}

	for _, tt := range tests {
		if got := formatBytes(tt.n); got != tt.want {
			t.Errorf("formatBytes(%d) = %q, want %q", tt.n, got, tt.want)
		}
	}
}

func TestOverallState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		states []RunState
		want   RunState
	}{
		{"all ok", []RunState{StateOK, StateOK}, StateOK},
		{"all failed", []RunState{StateFailed, StateFailed}, StateFailed},
		{"mixed", []RunState{StateOK, StateFailed}, StateIncomplete},
		{"single ok", []RunState{StateOK}, StateOK},
		{"single failed", []RunState{StateFailed}, StateFailed},
		// A target still running counts the same as failed here: only a
		// state of StateOK counts as succeeded, so overallState never
		// reports ok or incomplete for a job that isn't actually done yet.
		{"one running, one ok", []RunState{StateRunning, StateOK}, StateIncomplete},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			targets := make([]TargetSnapshot, len(tt.states))
			for i, s := range tt.states {
				targets[i] = TargetSnapshot{State: s}
			}

			if got := overallState(targets); got != tt.want {
				t.Errorf("overallState(%v) = %q, want %q", tt.states, got, tt.want)
			}
		})
	}
}

func TestNewStatusStoreStartsIdle(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()
	snap := store.Snapshot()

	if len(snap) != 1 {
		t.Fatalf("snapshot() = %d jobs, want 1", len(snap))
	}

	j := snap[0]
	if j.Name != "test" || j.State != StateIdle || j.Interval != "1m0s" || j.IntervalDuration != time.Minute {
		t.Errorf("snapshot()[0] = %+v, want idle job %q with interval 1m0s", j, "test")
	}

	if len(j.Targets) != 2 {
		t.Fatalf("snapshot()[0].Targets = %d, want 2", len(j.Targets))
	}

	for i, tgt := range j.Targets {
		if tgt.State != StateIdle {
			t.Errorf("target[%d].State = %q, want idle", i, tgt.State)
		}
	}
}

func TestStatusStoreLifecycleSuccess(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	store.Starting("test")
	store.TargetDone("test", 0, nil)
	store.TargetDone("test", 1, nil)

	if got := store.Finished("test", nil, 2048, nil); got != StateOK {
		t.Errorf("finished() = %q, want ok", got)
	}

	snap := store.Snapshot()[0]

	if snap.State != StateOK {
		t.Errorf("job State = %q, want ok", snap.State)
	}

	if snap.Duration == "" {
		t.Error("job Duration is empty after finished()")
	}

	if snap.Size != "2.0 KiB" {
		t.Errorf("job Size = %q, want %q", snap.Size, "2.0 KiB")
	}

	if snap.SizeBytes != 2048 {
		t.Errorf("job SizeBytes = %d, want 2048", snap.SizeBytes)
	}

	if want := snap.LastEnd.Sub(snap.LastStart); snap.LastDuration != want {
		t.Errorf("job LastDuration = %v, want %v", snap.LastDuration, want)
	}

	if snap.LastSuccess.IsZero() || !snap.LastSuccess.Equal(snap.LastEnd) {
		t.Errorf("job LastSuccess = %v, want LastEnd %v", snap.LastSuccess, snap.LastEnd)
	}

	for i, tgt := range snap.Targets {
		if tgt.State != StateOK {
			t.Errorf("target[%d].State = %q, want ok", i, tgt.State)
		}
	}
}

// TestStatusStoreLastSuccessOnlyOnOK verifies that LastSuccess moves only
// when a run ends ok: an incomplete or failed run after it leaves it at the
// earlier ok run's end.
func TestStatusStoreLastSuccessOnlyOnOK(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()
	boom := errors.New("boom")

	store.Starting("test")
	store.TargetDone("test", 0, nil)
	store.TargetDone("test", 1, boom)

	if got := store.Finished("test", boom, 1024, nil); got != StateIncomplete {
		t.Fatalf("finished() = %q, want incomplete", got)
	}

	if got := store.Snapshot()[0].LastSuccess; !got.IsZero() {
		t.Errorf("LastSuccess after an incomplete run = %v, want zero", got)
	}

	store.Starting("test")
	store.TargetDone("test", 0, nil)
	store.TargetDone("test", 1, nil)
	store.Finished("test", nil, 2048, nil)

	lastOK := store.Snapshot()[0].LastSuccess
	if lastOK.IsZero() {
		t.Fatal("LastSuccess after an ok run is zero")
	}

	for _, errs := range [][2]error{{nil, boom}, {boom, boom}} {
		store.Starting("test")
		store.TargetDone("test", 0, errs[0])
		store.TargetDone("test", 1, errs[1])
		store.Finished("test", boom, 0, nil)

		if got := store.Snapshot()[0].LastSuccess; !got.Equal(lastOK) {
			t.Errorf("LastSuccess after a %s run = %v, want unchanged %v", store.Snapshot()[0].State, got, lastOK)
		}
	}
}

// TestJobSnapshotJSONOmitsRawValues verifies that the raw values kept for
// the metrics don't reach /api/status, /api/live or peer pushes.
func TestJobSnapshotJSONOmitsRawValues(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()
	store.Starting("test")
	store.TargetDone("test", 0, nil)
	store.TargetDone("test", 1, nil)
	store.Finished("test", nil, 2048, nil)

	data, err := json.Marshal(store.Snapshot()[0])
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}

	for _, key := range []string{"SizeBytes", "LastDuration", "LastSuccess", "IntervalDuration"} {
		if _, ok := fields[key]; ok {
			t.Errorf("JSON has %q, want it left out: %s", key, data)
		}
	}
}

// TestStatusStoreLifecycleIncomplete verifies that a run where some targets
// succeeded and others failed is reported as incomplete, not failed — the
// backup did land somewhere, so that's worth distinguishing from a total
// failure. Size is still recorded too, since staging must have produced a
// complete file for the successful target to have gotten a copy of it.
func TestStatusStoreLifecycleIncomplete(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()
	boom := errors.New("boom")

	store.Starting("test")
	store.TargetDone("test", 0, nil)
	store.TargetDone("test", 1, boom)

	if got := store.Finished("test", boom, 2048, nil); got != StateIncomplete {
		t.Errorf("finished() = %q, want incomplete", got)
	}

	snap := store.Snapshot()[0]

	if snap.State != StateIncomplete || snap.Error != "boom" {
		t.Errorf("job = {state: %q, error: %q}, want {incomplete, boom}", snap.State, snap.Error)
	}

	if snap.Size != "2.0 KiB" {
		t.Errorf("job Size = %q, want %q (one target did get a complete copy)", snap.Size, "2.0 KiB")
	}

	if snap.Targets[0].State != StateOK {
		t.Errorf("target[0].State = %q, want ok", snap.Targets[0].State)
	}

	if snap.Targets[1].State != StateFailed || snap.Targets[1].Error != "boom" {
		t.Errorf("target[1] = {state: %q, error: %q}, want {failed, boom}", snap.Targets[1].State, snap.Targets[1].Error)
	}
}

// TestStatusStoreLifecycleTotalFailure verifies that a run where every
// target failed is still reported as failed (not incomplete), with no size
// reported since nothing succeeded.
func TestStatusStoreLifecycleTotalFailure(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()
	boom := errors.New("boom")

	store.Starting("test")
	store.TargetDone("test", 0, boom)
	store.TargetDone("test", 1, boom)

	if got := store.Finished("test", boom, 0, nil); got != StateFailed {
		t.Errorf("finished() = %q, want failed", got)
	}

	snap := store.Snapshot()[0]

	if snap.State != StateFailed || snap.Error != "boom" {
		t.Errorf("job = {state: %q, error: %q}, want {failed, boom}", snap.State, snap.Error)
	}

	if snap.Size != "" || snap.SizeBytes != 0 {
		t.Errorf("job Size/SizeBytes = %q/%d after every target failed, want empty/0 (no successful write to report)", snap.Size, snap.SizeBytes)
	}

	if !snap.LastSuccess.IsZero() {
		t.Errorf("job LastSuccess = %v after every target failed, want zero", snap.LastSuccess)
	}

	if snap.Targets[0].State != StateFailed || snap.Targets[1].State != StateFailed {
		t.Errorf("targets = %+v, want both failed", snap.Targets)
	}
}

func TestStatusStoreStartingResetsPriorError(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()
	boom := errors.New("boom")

	store.Starting("test")
	store.TargetDone("test", 0, boom)
	store.Finished("test", boom, 0, nil)

	store.Starting("test")

	snap := store.Snapshot()[0]
	if snap.State != StateRunning || snap.Error != "" {
		t.Errorf("job after restart = {state: %q, error: %q}, want {running, \"\"}", snap.State, snap.Error)
	}

	if snap.Targets[0].State != StateRunning || snap.Targets[0].Error != "" {
		t.Errorf("target[0] after restart = {state: %q, error: %q}, want {running, \"\"}", snap.Targets[0].State, snap.Targets[0].Error)
	}
}

func TestStatusStoreUnknownJobAndTargetAreNoOps(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	// None of these name/index an existing job or target; they must not
	// panic and must leave the known job's status untouched.
	store.Starting("nope")
	store.TargetDone("nope", 0, nil)
	store.TargetDone("test", 99, nil)
	store.TargetDone("test", -1, nil)
	store.Finished("nope", nil, 0, nil)

	snap := store.Snapshot()[0]
	if snap.State != StateIdle {
		t.Errorf("job State = %q after no-op calls, want idle", snap.State)
	}
}

func TestNewStatusStoreInitializesNextRunFromStartTime(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	cfg := &config.Config{Name: "test", Interval: time.Hour, StartTime: start}

	store := NewStore([]*config.Config{cfg})

	if got := store.Snapshot()[0].NextRun; !got.Equal(start) {
		t.Errorf("snapshot()[0].NextRun = %v, want %v", got, start)
	}
}

func TestStatusStoreDisabledJobHasNoNextRun(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	cfg := &config.Config{Name: "test", Interval: time.Hour, StartTime: start, Disabled: true}

	store := NewStore([]*config.Config{cfg})

	snap := store.Snapshot()[0]
	if !snap.Disabled || !snap.NextRun.IsZero() {
		t.Fatalf("disabled job snapshot = Disabled %v, NextRun %v; want true, zero", snap.Disabled, snap.NextRun)
	}

	// A schedule still winding down can't give it a next run.
	store.SetNextRun("test", start)

	if got := store.Snapshot()[0].NextRun; !got.IsZero() {
		t.Errorf("NextRun after SetNextRun = %v, want zero for a disabled job", got)
	}

	enabled := *cfg
	enabled.Disabled = false
	store.Upsert(&enabled)
	store.SetNextRun("test", start)

	if snap := store.Snapshot()[0]; snap.Disabled || !snap.NextRun.Equal(start) {
		t.Errorf("after enabling, snapshot = Disabled %v, NextRun %v; want false, %v", snap.Disabled, snap.NextRun, start)
	}

	store.Upsert(cfg)

	if snap := store.Snapshot()[0]; !snap.Disabled || !snap.NextRun.IsZero() {
		t.Errorf("after disabling again, snapshot = Disabled %v, NextRun %v; want true, zero", snap.Disabled, snap.NextRun)
	}
}

func TestNewStatusStoreNextRunZeroWithoutStartTime(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	if got := store.Snapshot()[0].NextRun; !got.IsZero() {
		t.Errorf("snapshot()[0].NextRun = %v, want zero", got)
	}
}

func TestStatusStoreSetNextRun(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	want := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	store.SetNextRun("test", want)

	if got := store.Snapshot()[0].NextRun; !got.Equal(want) {
		t.Errorf("snapshot()[0].NextRun = %v, want %v", got, want)
	}

	// Unknown job name must not panic and must not create an entry.
	store.SetNextRun("nope", want)
}

func TestStatusStoreSeedLastRunSuccess(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	start := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	end := start.Add(5 * time.Second)

	store.SeedLastRun("test", start, end, StateOK, "", 2048)

	snap := store.Snapshot()[0]

	if snap.State != StateOK {
		t.Errorf("job State = %q, want ok", snap.State)
	}

	if !snap.LastStart.Equal(start) || !snap.LastEnd.Equal(end) {
		t.Errorf("job LastStart/LastEnd = %v/%v, want %v/%v", snap.LastStart, snap.LastEnd, start, end)
	}

	if snap.Duration != "5s" || snap.LastDuration != 5*time.Second {
		t.Errorf("job Duration/LastDuration = %q/%v, want %q/%v", snap.Duration, snap.LastDuration, "5s", 5*time.Second)
	}

	if snap.Size != "2.0 KiB" || snap.SizeBytes != 2048 {
		t.Errorf("job Size/SizeBytes = %q/%d, want %q/2048", snap.Size, snap.SizeBytes, "2.0 KiB")
	}

	// Last success is tracked from this process's start only.
	if !snap.LastSuccess.IsZero() {
		t.Errorf("job LastSuccess = %v after seeding, want zero", snap.LastSuccess)
	}
}

func TestStatusStoreSeedLastRunFailure(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	start := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	end := start.Add(time.Second)

	store.SeedLastRun("test", start, end, StateFailed, "boom", 0)

	snap := store.Snapshot()[0]

	if snap.State != StateFailed || snap.Error != "boom" {
		t.Errorf("job = {state: %q, error: %q}, want {failed, boom}", snap.State, snap.Error)
	}

	if snap.Size != "" {
		t.Errorf("job Size = %q after seeding a failed run, want empty", snap.Size)
	}
}

func TestStatusStoreSeedLastRunIncomplete(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	start := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	end := start.Add(time.Second)

	store.SeedLastRun("test", start, end, StateIncomplete, "boom", 2048)

	snap := store.Snapshot()[0]

	if snap.State != StateIncomplete || snap.Error != "boom" {
		t.Errorf("job = {state: %q, error: %q}, want {incomplete, boom}", snap.State, snap.Error)
	}

	if snap.Size != "2.0 KiB" {
		t.Errorf("job Size = %q, want %q (an incomplete run still had a complete backup)", snap.Size, "2.0 KiB")
	}
}

func TestStatusStoreSeedLastRunUnknownJobIsNoOp(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	store.SeedLastRun("nope", time.Time{}, time.Time{}, StateOK, "", 0)

	snap := store.Snapshot()[0]
	if snap.State != StateIdle {
		t.Errorf("job State = %q after seeding an unknown job, want idle", snap.State)
	}
}

// TestStatusStoreRetryStartingTouchesOnlyGivenTargets verifies RetryStarting
// resets state/error only for the named targets, leaving every other
// target's already-recorded outcome untouched — unlike Starting, which
// resets the whole job.
func TestStatusStoreRetryStartingTouchesOnlyGivenTargets(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()
	boom := errors.New("boom")

	store.Starting("test")
	store.TargetDone("test", 0, boom)
	store.TargetDone("test", 1, nil)
	store.Finished("test", boom, 1024, nil)

	store.RetryStarting("test", []string{"sibling"})

	snap := store.Snapshot()[0]

	if snap.Targets[0].State != StateRunning || snap.Targets[0].Error != "" {
		t.Errorf("retried target[0] = {state: %q, error: %q}, want {running, \"\"}", snap.Targets[0].State, snap.Targets[0].Error)
	}

	if snap.Targets[1].State != StateOK {
		t.Errorf("untouched target[1].State = %q, want ok (RetryStarting must not touch it)", snap.Targets[1].State)
	}

	if snap.LastStart.IsZero() {
		t.Error("job LastStart still zero after RetryStarting, want it updated")
	}
}

func TestStatusStoreRetryStartingUnknownJobIsNoOp(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	store.RetryStarting("nope", []string{"sibling"})

	snap := store.Snapshot()[0]
	if snap.State != StateIdle {
		t.Errorf("job State = %q after RetryStarting on an unknown job, want idle", snap.State)
	}
}

// TestStatusStoreFailedTargets verifies FailedTargets returns exactly the
// server names of targets currently in StateFailed, in target order.
func TestStatusStoreFailedTargets(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()
	boom := errors.New("boom")

	store.Starting("test")
	store.TargetDone("test", 0, boom)
	store.TargetDone("test", 1, nil)
	store.Finished("test", boom, 1024, nil)

	if got := store.FailedTargets("test"); len(got) != 1 || got[0] != "sibling" {
		t.Errorf("FailedTargets() = %v, want [sibling]", got)
	}
}

func TestStatusStoreFailedTargetsNoneFailed(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	store.Starting("test")
	store.TargetDone("test", 0, nil)
	store.TargetDone("test", 1, nil)
	store.Finished("test", nil, 1024, nil)

	if got := store.FailedTargets("test"); got != nil {
		t.Errorf("FailedTargets() = %v, want nil", got)
	}
}

func TestStatusStoreFailedTargetsUnknownJob(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	if got := store.FailedTargets("nope"); got != nil {
		t.Errorf("FailedTargets(nope) = %v, want nil", got)
	}
}

func TestStatusStoreSnapshotIsIndependentCopy(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore()

	snap := store.Snapshot()
	snap[0].Targets[0].State = StateFailed

	fresh := store.Snapshot()
	if fresh[0].Targets[0].State != StateIdle {
		t.Error("mutating a snapshot's target slice leaked back into the store")
	}
}

// assertClosed fails the test unless ch is closed, i.e. the store reported a
// change since ch was handed out.
func assertClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-ch:
	default:
		t.Errorf("%s: Changed() channel not closed, want a change notification", what)
	}
}

func TestStatusStoreChangedFiresOnEveryMutation(t *testing.T) {
	t.Parallel()

	s, _ := newTestStore()

	mutations := []struct {
		name string
		fn   func()
	}{
		{"Starting", func() { s.Starting("test") }},
		{"TargetDone", func() { s.TargetDone("test", 0, errors.New("boom")) }},
		{"SetNextRun", func() { s.SetNextRun("test", time.Now()) }},
		{"Finished", func() { s.Finished("test", nil, 1, nil) }},
		{"RefreshJobState", func() { s.RefreshJobState("test") }},
		{"RetryStarting", func() { s.RetryStarting("test", []string{"sibling"}) }},
		{"SeedLastRun", func() { s.SeedLastRun("test", time.Now(), time.Now(), StateOK, "", 1) }},
		{"SeedTargetRun", func() { s.SeedTargetRun("test", "nas", StateOK, "") }},
	}

	for _, m := range mutations {
		ch := s.Changed()

		m.fn()
		assertClosed(t, ch, m.name)

		select {
		case <-s.Changed():
			t.Errorf("%s: Changed() after the notification is already closed, want a fresh channel", m.name)
		default:
		}
	}
}

func TestStatusStoreUpsertAndRemove(t *testing.T) {
	t.Parallel()

	b := &config.Config{Name: "b", Targets: []config.Target{{ServerName: "nas", Bucket: "x"}}}
	s := NewStore([]*config.Config{b})

	s.TargetDone("b", 0, errors.New("boom"))

	s.Upsert(&config.Config{Name: "a", Interval: time.Hour})
	s.Upsert(&config.Config{Name: "b", Targets: []config.Target{{ServerName: "nas", Bucket: "x"}, {ServerName: "remote", Bucket: "y"}}})

	snap := s.Snapshot()
	if len(snap) != 2 || snap[0].Name != "a" || snap[0].Interval != "1h0m0s" || snap[1].Name != "b" {
		t.Fatalf("Snapshot() = %+v, want a then b", snap)
	}

	if got := snap[1].Targets; len(got) != 2 || got[0].State != StateFailed || got[1].State != StateIdle {
		t.Errorf("b targets = %+v, want the kept failed target plus a new idle one", got)
	}

	s.Remove("a")
	s.Remove("missing")

	if snap := s.Snapshot(); len(snap) != 1 || snap[0].Name != "b" {
		t.Errorf("after Remove, Snapshot() = %+v", snap)
	}
}

func TestStatusStoreUpsertInterval(t *testing.T) {
	t.Parallel()

	s := NewStore([]*config.Config{{Name: "a", Interval: time.Hour}})

	if got := s.Snapshot()[0].IntervalDuration; got != time.Hour {
		t.Errorf("IntervalDuration = %v, want 1h", got)
	}

	s.Upsert(&config.Config{Name: "a"})

	if got := s.Snapshot()[0]; got.IntervalDuration != 0 || got.Interval != "" {
		t.Errorf("after dropping the interval: Interval/IntervalDuration = %q/%v, want \"\"/0", got.Interval, got.IntervalDuration)
	}
}
