// Package status is the web UI's live read-model of job and receiver state:
// in-memory stores that the pipeline and the receiver API update as runs and
// uploads happen, and that the dashboard reads (GET /api/status,
// /api/receivers) and watches through each store's Changed channel (the
// /api/live WebSocket). PeerStore holds the status other instances push to
// this one (see the peerstatus package). Nothing here is persisted; past
// runs are seeded back in from the state db at startup (see
// Store.SeedLastRun).
package status

import (
	"cmp"
	"fmt"
	"slices"
	"sync"
	"time"

	"nilswitt.dev/go-backup-tool/internal/backup/config"
)

// RunState is the lifecycle state of a job or target as shown in the web UI
// (see webui.go). A target's own state is always one of idle/running/ok/
// failed — StateIncomplete only ever applies at the job level, summarizing
// a run where its targets disagreed (see overallState).
type RunState string

// The RunState values a job or target can be in.
const (
	StateIdle       RunState = "idle"       // configured, never run yet (or waiting for its next interval)
	StateRunning    RunState = "running"    // currently executing
	StateOK         RunState = "ok"         // last run succeeded (every target succeeded)
	StateIncomplete RunState = "incomplete" // job only: last run succeeded on some targets but not all
	StateFailed     RunState = "failed"     // last run failed (every target failed, or the run never reached the targets at all)
)

// TargetSnapshot is one job target's current status, as reported over
// /api/status.
type TargetSnapshot struct {
	Server string `json:"server"`
	// ServerUUID is a remote server's configured server-uuid: (the
	// destination instance's server UUID), omitted when unset.
	ServerUUID string   `json:"server_uuid,omitempty"`
	Bucket     string   `json:"bucket"`
	Kind       string   `json:"kind"`
	State      RunState `json:"state"`
	Error      string   `json:"error,omitempty"`
}

// JobSnapshot is one job's current status, as reported over /api/status.
type JobSnapshot struct {
	Name string `json:"name"`

	// Kind is the job's type: "backup" or "on-change". Source and Watching
	// are an on-change job's source path and whether it's watched for
	// changes between scans.
	Kind     string `json:"kind"`
	Source   string `json:"source,omitempty"`
	Watching bool   `json:"watching,omitempty"`

	// Disabled is a job that isn't scheduled (see config.FileJob.Disabled):
	// it runs only when started by hand, so NextRun stays zero.
	Disabled bool `json:"disabled,omitempty"`

	Interval  string           `json:"interval,omitempty"`
	State     RunState         `json:"state"`
	LastStart time.Time        `json:"last_start"`
	LastEnd   time.Time        `json:"last_end"`
	NextRun   time.Time        `json:"next_run"` // zero if not (yet) scheduled, e.g. a one-shot job that already ran
	Duration  string           `json:"duration,omitempty"`
	Size      string           `json:"size,omitempty"` // encrypted object size from the last successful run; sticky across a later failure
	Error     string           `json:"error,omitempty"`
	Targets   []TargetSnapshot `json:"targets"`

	// Files are the backup's files as of the last finished run, one per
	// command (see config.Config.Sources): whether each was produced, not
	// whether each target received it (that's Targets). Empty until the job
	// first finishes in this process.
	Files []FileSnapshot `json:"files,omitempty"`

	// The raw values behind the display strings above, for the Prometheus
	// metrics (see the metrics package). They're left out of the JSON, so
	// /api/status, /api/live and peer pushes don't change.
	//
	// SizeBytes is Size's byte count, sticky like Size. LastDuration is
	// Duration's. LastSuccess is when the most recent run that ended ok
	// (not incomplete) finished, tracked from this process's start only:
	// SeedLastRun leaves it zero. IntervalDuration is the job's interval:,
	// 0 for a job that doesn't repeat.
	SizeBytes        int64         `json:"-"`
	LastDuration     time.Duration `json:"-"`
	LastSuccess      time.Time     `json:"-"`
	IntervalDuration time.Duration `json:"-"`
}

// FileSnapshot is one file of a job's last run (see JobSnapshot.Files):
// Name under the backup's key, the Command that produced it, and whether
// producing (running, encrypting and staging) it succeeded.
type FileSnapshot struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	State   RunState `json:"state"`
	Size    string   `json:"size,omitempty"` // encrypted size; only when State is ok
	Error   string   `json:"error,omitempty"`
}

// NewFileSnapshot builds name's FileSnapshot for command: ok with its
// encrypted size when err is nil, failed with err's message otherwise.
func NewFileSnapshot(name, command string, size int64, err error) FileSnapshot {
	f := FileSnapshot{Name: name, Command: command}
	SetOutcome(&f.State, &f.Error, err)

	if err == nil {
		f.Size = formatBytes(size)
	}

	return f
}

// Store tracks the live state of every configured job and its targets,
// updated as jobs execute (see the pipeline package) and read by the web UI's
// HTTP handlers. Safe for concurrent use: jobs run concurrently with each
// other and with any number of status requests.
type Store struct {
	mu    sync.Mutex
	jobs  map[string]*JobSnapshot
	order []string // job names in config order, for stable UI listing
	changeNotifier
}

// changeNotifier lets any number of watchers (see the web UI's live status
// WebSocket, live.go) wait for the next change to the store it's embedded
// in: Changed hands out the current channel, and every mutation closes it —
// waking every watcher at once — and replaces it with a fresh one. The
// embedding store guards changed with its own mu.
type changeNotifier struct {
	changed chan struct{}
}

func newChangeNotifier() changeNotifier {
	return changeNotifier{changed: make(chan struct{})}
}

// notifyLocked wakes every watcher currently waiting on Changed's channel.
// Mutators defer it right after deferring mu.Unlock, so it runs first —
// still under the lock — once the change is fully applied.
func (n *changeNotifier) notifyLocked() {
	close(n.changed)
	n.changed = make(chan struct{})
}

// Changed returns a channel that is closed on the store's next change.
// Watchers should re-read the store's Snapshot after it fires, then call
// Changed again for the change after that.
func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.changed
}

// NewStore builds a Store with one idle entry per job in jobs,
// preserving their order.
func NewStore(jobs []*config.Config) *Store {
	s := &Store{jobs: make(map[string]*JobSnapshot, len(jobs)), changeNotifier: newChangeNotifier()}

	for _, j := range jobs {
		s.jobs[j.Name] = newJobSnapshot(j)
		s.order = append(s.order, j.Name)
	}

	return s
}

// newJobSnapshot is job's idle, never-run entry.
func newJobSnapshot(job *config.Config) *JobSnapshot {
	snap := &JobSnapshot{Name: job.Name, State: StateIdle, Targets: idleTargets(job)}
	snap.setConfig(job)

	if !job.StartTime.IsZero() && !job.Disabled {
		snap.NextRun = job.StartTime
	}

	return snap
}

// setConfig copies job's interval, type, whether it's disabled and, for an
// on-change job, its source onto j. A disabled job has no next run.
func (j *JobSnapshot) setConfig(job *config.Config) {
	j.Interval = intervalString(job.Interval)
	j.IntervalDuration = max(job.Interval, 0)
	j.Kind = string(cmp.Or(job.Kind, config.JobKindBackup))
	j.Source, j.Watching = job.Source.Path, job.Source.Watch
	j.Disabled = job.Disabled

	if j.Disabled {
		j.NextRun = time.Time{}
	}
}

func idleTargets(job *config.Config) []TargetSnapshot {
	targets := make([]TargetSnapshot, len(job.Targets))
	for i, t := range job.Targets {
		targets[i] = TargetSnapshot{Server: t.ServerName, ServerUUID: t.ServerUUID, Bucket: t.Bucket, Kind: string(t.Kind), State: StateIdle}
	}

	return targets
}

// Upsert adds job as an idle entry (kept in name order among the others), or
// — for a job already present, e.g. one just edited in the web UI — updates
// its interval and targets, keeping its last-run info and each target whose
// server and bucket are unchanged.
func (s *Store) Upsert(job *config.Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	j, ok := s.jobs[job.Name]
	if !ok {
		s.jobs[job.Name] = newJobSnapshot(job)
		s.order = append(s.order, job.Name)
		slices.Sort(s.order)

		return
	}

	j.setConfig(job)

	targets := idleTargets(job)
	for i := range targets {
		idx := slices.IndexFunc(j.Targets, func(t TargetSnapshot) bool {
			return t.Server == targets[i].Server && t.Bucket == targets[i].Bucket
		})
		if idx >= 0 {
			targets[i].State, targets[i].Error = j.Targets[idx].State, j.Targets[idx].Error
		}
	}

	j.Targets = targets
}

// Remove drops job name, e.g. once it's deleted in the web UI. A run still
// in flight for it keeps going; its updates are then ignored.
func (s *Store) Remove(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	if _, ok := s.jobs[name]; !ok {
		return
	}

	delete(s.jobs, name)
	s.order = slices.DeleteFunc(s.order, func(n string) bool { return n == name })
}

// LastStart returns when job name's most recent run started, the zero Time
// if it hasn't run (or isn't known).
func (s *Store) LastStart(name string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()

	if j, ok := s.jobs[name]; ok {
		return j.LastStart
	}

	return time.Time{}
}

// intervalString renders d for display, or "" for a job that doesn't repeat.
func intervalString(d time.Duration) string {
	if d <= 0 {
		return ""
	}

	return d.String()
}

// formatBytes renders n as a human-readable, binary (1024-based) size, e.g.
// "12.3 MB", matching the convention tools like du/ls -lh use.
func formatBytes(n int64) string {
	return FormatSize(n, 1024, "KMGTPE", true)
}

// FormatSize renders n as a human-readable size, dividing repeatedly by unit
// (1024 for binary, 1000 for decimal) and picking the matching letter from
// suffixes; binarySuffix appends "iB" (e.g. "MiB") instead of "B" (e.g.
// "MB"). Shared by formatBytes here and pipeline's formatReportBytes, which
// otherwise duplicate this exact algorithm for their own base/suffix
// conventions.
func FormatSize(n, unit int64, suffixes string, binarySuffix bool) string {
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}

	div, exp := unit, 0

	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}

	if binarySuffix {
		return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), suffixes[exp])
	}

	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), suffixes[exp])
}

// SetOutcome sets *state/*errText to reflect err: failed/err.Error() when
// err is non-nil, ok/"" otherwise. Shared by Store.TargetDone (job
// targets) and ReceiverStore.Record (receivers), which track the same
// shape of live status for two different kinds of item, and by
// pipeline.Runner's target-run persistence.
func SetOutcome(state *RunState, errText *string, err error) {
	if err != nil {
		*state = StateFailed
		*errText = err.Error()

		return
	}

	*state = StateOK
	*errText = ""
}

// setSizeIfSucceeded sets j's Size (and SizeBytes) to size when state
// indicates at least one target succeeded (ok or incomplete), leaving them
// unchanged otherwise (a job's displayed size is sticky across a later
// failed run — see Finished's doc comment). Shared by Finished and
// SeedLastRun.
func (j *JobSnapshot) setSizeIfSucceeded(state RunState, size int64) {
	if state == StateOK || state == StateIncomplete {
		j.Size = formatBytes(size)
		j.SizeBytes = size
	}
}

// setTimes records a run that started at start and ended at end on j.
func (j *JobSnapshot) setTimes(start, end time.Time) {
	j.LastStart = start
	j.LastEnd = end
	j.LastDuration = end.Sub(start)
	j.Duration = j.LastDuration.Round(time.Millisecond).String()
}

// Starting marks name as running, resetting its (and its targets') last
// error so a fresh run starts clean.
func (s *Store) Starting(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	j, ok := s.jobs[name]
	if !ok {
		return
	}

	j.State = StateRunning
	j.LastStart = time.Now()
	j.Error = ""

	for i := range j.Targets {
		j.Targets[i].State = StateRunning
		j.Targets[i].Error = ""
	}
}

// TargetDone records the outcome of job name's target at index (index-aligned
// with the job's targets:, per runPipeline's targetErrs).
func (s *Store) TargetDone(name string, index int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	j, ok := s.jobs[name]
	if !ok || index < 0 || index >= len(j.Targets) {
		return
	}

	SetOutcome(&j.Targets[index].State, &j.Targets[index].Error, err)
}

// SetNextRun records job name's next scheduled run time, for display in the
// web UI. Called by runner.schedule whenever it computes (or recomputes) the
// time it's about to wait for. It's ignored for a disabled job, whose
// schedule may still be winding down.
func (s *Store) SetNextRun(name string, next time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	j, ok := s.jobs[name]
	if !ok || j.Disabled {
		return
	}

	j.NextRun = next
}

// Finished records job name's overall outcome and duration once its run
// completes, deriving the overall state from each target's own already-
// recorded outcome (see TargetDone) rather than solely from err != nil: a
// job whose targets succeeded and failed in a mix is reported as
// incomplete, not failed — the backup did land somewhere. Likewise, a run
// that produced only some of its files is incomplete, and one that
// produced none is failed (see jobState). It returns the state it recorded
// (or "" if name is unknown), so a caller that persists its own summary of
// the run (see pipeline's Runner.recordJobRun) can stay consistent with the live
// store without re-deriving it.
//
// size is the encrypted files' total byte count; it's recorded whenever at
// least one target succeeded (ok or incomplete), since staging must have
// produced complete files of exactly that size for any target to have
// gotten a copy of them — a run that reached no target at all (every target
// failed, or the pipeline never got that far) leaves Size showing the last
// successful run's size instead of misrepresenting 0 or a partial count as
// a real backup. files (each file's outcome) replaces the job's Files,
// unless nil.
func (s *Store) Finished(name string, err error, size int64, files []FileSnapshot) RunState {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	j, ok := s.jobs[name]
	if !ok {
		return ""
	}

	j.setTimes(j.LastStart, time.Now())

	if files != nil {
		j.Files = slices.Clone(files)
	}

	j.State = jobState(j)

	j.Error = ""
	if err != nil {
		j.Error = err.Error()
	}

	j.setSizeIfSucceeded(j.State, size)

	if j.State == StateOK {
		j.LastSuccess = j.LastEnd
	}

	return j.State
}

// jobState is j's overall state: its targets' (see overallState), but
// incomplete rather than ok when some of the backup's files failed to be
// produced, and failed when none were.
func jobState(j *JobSnapshot) RunState {
	state := overallState(j.Targets)

	failedFiles := 0

	for _, f := range j.Files {
		if f.State == StateFailed {
			failedFiles++
		}
	}

	switch {
	case failedFiles == 0:
		return state
	case failedFiles == len(j.Files):
		return StateFailed
	case state == StateOK:
		return StateIncomplete
	default:
		return state
	}
}

// overallState summarizes targets (a job's current per-target states) into
// one job-level RunState: ok if every target succeeded, failed if none did,
// incomplete if some but not all did.
func overallState(targets []TargetSnapshot) RunState {
	succeeded := 0

	for _, t := range targets {
		if t.State == StateOK {
			succeeded++
		}
	}

	switch {
	case succeeded == len(targets):
		return StateOK
	case succeeded == 0:
		return StateFailed
	default:
		return StateIncomplete
	}
}

// RefreshJobState recomputes job name's overall state from its targets'
// current outcomes (see overallState), for a caller that updates a single
// target's outcome outside the normal Starting/Finished run bracket — namely
// pipeline.Runner.RunOutstandingUploadRetries, once a target upload that
// failed during a run finally succeeds on a later background retry. Clears
// the job's recorded error once every target is now OK, matching Finished's
// own success handling.
func (s *Store) RefreshJobState(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	j, ok := s.jobs[name]
	if !ok {
		return
	}

	j.State = jobState(j)

	if j.State == StateOK {
		j.Error = ""
	}
}

// SeedLastRun initializes job name's snapshot from a previously persisted
// run (see the store package's GetLastRun), so a restart's web UI can still
// show when the job last ran instead of reverting to "never" until it next
// runs. Called once at startup, before any job's own goroutine can call
// starting/finished, so it never races an actual run.
func (s *Store) SeedLastRun(name string, start, end time.Time, state RunState, errText string, size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	j, ok := s.jobs[name]
	if !ok {
		return
	}

	j.State = state
	j.setTimes(start, end)
	j.Error = errText

	// LastSuccess stays unset: it's tracked from this process's start only.
	j.setSizeIfSucceeded(state, size)
}

// SeedTargetRun initializes job name's target whose server matches target
// from a previously persisted result (see store.ListTargetRuns), mirroring
// SeedLastRun's reasoning one level down: a restart's web UI can still show
// each target's last outcome instead of every target reverting to "idle"
// until it next runs. Called once at startup, before any job's own goroutine
// can call Starting/TargetDone, so it never races an actual run.
func (s *Store) SeedTargetRun(name, target string, state RunState, errText string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	j, ok := s.jobs[name]
	if !ok {
		return
	}

	for i := range j.Targets {
		if j.Targets[i].Server == target {
			j.Targets[i].State = state
			j.Targets[i].Error = errText

			return
		}
	}
}

// RetryStarting marks name's targets (identified by TargetSnapshot.Server)
// as running, resetting each one's last error, the same way Starting does —
// but, unlike Starting, leaves every other target's already-recorded state
// untouched, since pipeline.Runner.RetryFailedTargets only re-runs this
// specific subset rather than the whole job. It still updates the job's own
// LastStart, so the dashboard's "last run" timestamp reflects this retry.
func (s *Store) RetryStarting(name string, targets []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.notifyLocked()

	j, ok := s.jobs[name]
	if !ok {
		return
	}

	j.LastStart = time.Now()

	for i := range j.Targets {
		if slices.Contains(targets, j.Targets[i].Server) {
			j.Targets[i].State = StateRunning
			j.Targets[i].Error = ""
		}
	}
}

// FailedTargets returns the server names of every target in name currently
// reported as failed, for the web UI's "retry failed targets" action (see
// handleRetryFailedTargets in webui/jobs.go) to determine which targets a retry
// request applies to. Returns nil if name is unknown or none are failed.
func (s *Store) FailedTargets(name string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	j, ok := s.jobs[name]
	if !ok {
		return nil
	}

	var out []string

	for _, t := range j.Targets {
		if t.State == StateFailed {
			out = append(out, t.Server)
		}
	}

	return out
}

// Snapshot returns every job's current status, in config-file order, each a
// copy safe to serialize (or otherwise use) without holding s.mu.
func (s *Store) Snapshot() []JobSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]JobSnapshot, 0, len(s.order))

	for _, name := range s.order {
		j := *s.jobs[name]
		j.Targets = append([]TargetSnapshot(nil), j.Targets...)
		j.Files = slices.Clone(j.Files)
		out = append(out, j)
	}

	return out
}
