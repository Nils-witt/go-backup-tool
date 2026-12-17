package pipeline

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nilswitt.dev/go-backup-tool/internal/backup/config"
	"nilswitt.dev/go-backup-tool/internal/backup/gpgkeys"
	"nilswitt.dev/go-backup-tool/internal/backup/objectstore"
	"nilswitt.dev/go-backup-tool/internal/backup/tarball"
)

func TestWriteLocalObject(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfg := &config.Config{Key: "backup.gpg"}
	tgt := &config.Target{Kind: config.ServerKindLocal, Bucket: "sub", LocalPath: dir}

	const content = "ciphertext bytes"

	if err := objectstore.WriteLocalObject(cfg, tgt, strings.NewReader(content)); err != nil {
		t.Fatalf("objectstore.WriteLocalObject() unexpected error: %v", err)
	}

	wantPath := filepath.Join(dir, "sub", "backup.gpg")

	got, err := os.ReadFile(wantPath) //nolint:gosec // wantPath is built from t.TempDir() plus fixed test literals
	if err != nil {
		t.Fatalf("reading written file: %v", err)
	}

	if string(got) != content {
		t.Errorf("written content = %q, want %q", got, content)
	}

	// No leftover temp file should remain in the destination directory.
	entries, err := os.ReadDir(filepath.Join(dir, "sub"))
	if err != nil {
		t.Fatalf("reading destination directory: %v", err)
	}

	if len(entries) != 1 {
		t.Errorf("destination directory entries = %v, want exactly the written file", entries)
	}
}

func TestWriteLocalObjectCreatesMissingDirectories(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfg := &config.Config{Key: "backup.gpg"}
	tgt := &config.Target{Kind: config.ServerKindLocal, Bucket: "does/not/exist", LocalPath: dir}

	if err := objectstore.WriteLocalObject(cfg, tgt, strings.NewReader("x")); err != nil {
		t.Fatalf("objectstore.WriteLocalObject() unexpected error: %v", err)
	}

	if _, err := os.Stat(objectstore.LocalObjectPath(cfg, tgt)); err != nil {
		t.Errorf("written file not found: %v", err)
	}
}

// stageTestContent stages content into a private temp file via the real
// stageBackup, for tests exercising uploadStagedToTargets/uploadTargetAttempt
// against a real file on disk the way runPipeline does, rather than an
// in-memory reader. It's returned as the run's only staged file, with no
// name, so it's stored flat at the run's key. The file is removed
// automatically when the test ends.
func stageTestContent(t *testing.T, content string) []stagedFile {
	t.Helper()

	path, n, err := stageBackup(&config.Config{}, strings.NewReader(content))
	if err != nil {
		t.Fatalf("stageBackup() unexpected error: %v", err)
	}

	if n != int64(len(content)) {
		t.Fatalf("stageBackup() bytesWritten = %d, want %d", n, len(content))
	}

	t.Cleanup(func() { _ = os.Remove(path) })

	return []stagedFile{{path: path, size: n}}
}

// collectTargetDone returns an onTargetDone callback safe for the
// concurrent use uploadStagedToTargets requires (every target's own
// goroutine calls it), plus a getter for what it collected so far, for
// tests that need to inspect each target's reported outcome.
func collectTargetDone(n int) (onDone func(index int, err error), results func() []error) {
	var mu sync.Mutex

	errs := make([]error, n)

	onDone = func(index int, err error) {
		mu.Lock()
		defer mu.Unlock()

		errs[index] = err
	}

	results = func() []error {
		mu.Lock()
		defer mu.Unlock()

		return append([]error(nil), errs...)
	}

	return onDone, results
}

func TestUploadStagedToTargetsLocal(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfg := &config.Config{
		Key: "backup.gpg",
		Targets: []config.Target{
			{ServerName: "nas", Kind: config.ServerKindLocal, Bucket: "sub", LocalPath: dir},
		},
	}

	const content = "hello from the pipeline"

	onDone, results := collectTargetDone(len(cfg.Targets))

	err := uploadStagedToTargets(t.Context(), runEnv{}, cfg, stageTestContent(t, content), onDone, discardLogger)
	if err != nil {
		t.Fatalf("uploadStagedToTargets() unexpected error: %v", err)
	}

	if targetErrs := results(); len(targetErrs) != 1 || targetErrs[0] != nil {
		t.Fatalf("uploadStagedToTargets() reported target results = %v, want [nil]", targetErrs)
	}

	got, err := os.ReadFile(objectstore.LocalObjectPath(cfg, &cfg.Targets[0]))
	if err != nil {
		t.Fatalf("reading written file: %v", err)
	}

	if string(got) != content {
		t.Errorf("written content = %q, want %q", got, content)
	}
}

// TestUploadStagedToTargetsContinuesAfterOneTargetFails verifies that a
// failure writing to one target (here, a local target whose destination
// directory path is occupied by a file, so os.MkdirAll for it errors)
// doesn't stop uploadStagedToTargets from finishing the other targets: they
// should still receive the full stream and succeed independently.
func TestUploadStagedToTargetsContinuesAfterOneTargetFails(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	// Make the "bad" target's parent directory path a regular file, so
	// writeLocalObject's os.MkdirAll for it fails.
	badParent := filepath.Join(dir, "blocked")
	if err := os.WriteFile(badParent, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("setting up blocked path: %v", err)
	}

	cfg := &config.Config{
		Key: "backup.gpg",
		Targets: []config.Target{
			{ServerName: "bad", Kind: config.ServerKindLocal, Bucket: "blocked/sub", LocalPath: dir},
			{ServerName: "good", Kind: config.ServerKindLocal, Bucket: "sub", LocalPath: dir},
		},
	}

	const content = "hello from the pipeline"

	onDone, results := collectTargetDone(len(cfg.Targets))

	err := uploadStagedToTargets(t.Context(), runEnv{}, cfg, stageTestContent(t, content), onDone, discardLogger)
	if err == nil {
		t.Fatal("uploadStagedToTargets() error = nil, want non-nil because the bad target failed")
	}

	targetErrs := results()
	if len(targetErrs) != 2 || targetErrs[0] == nil {
		t.Fatalf("uploadStagedToTargets() reported target results = %v, want [<err>, nil]", targetErrs)
	}

	if targetErrs[1] != nil {
		t.Errorf("uploadStagedToTargets() good target err = %v, want nil (other target's failure shouldn't affect it)", targetErrs[1])
	}

	got, err := os.ReadFile(objectstore.LocalObjectPath(cfg, &cfg.Targets[1]))
	if err != nil {
		t.Fatalf("reading good target's written file: %v", err)
	}

	if string(got) != content {
		t.Errorf("good target written content = %q, want %q", got, content)
	}
}

// TestUploadStagedToTargetsIsolatesSlowTarget guards against a bug fixed
// earlier: every target now opens its own independent handle on the staged
// file and uploads in its own goroutine, so a target that's slow or stuck
// (here, a remote target whose dial never completes) cannot block or
// corrupt any other target's upload, unlike an earlier design that streamed
// the backup directly to every target through one shared reader.
func TestUploadStagedToTargetsIsolatesSlowTarget(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	id := testServerIdentity(t)
	cfg := &config.Config{
		Key: "backup.gpg",
		Targets: []config.Target{
			{ServerName: "sibling-instance", Kind: config.ServerKindRemote, Endpoint: "http://10.255.255.1:8050", Bucket: "from-primary"},
			{ServerName: "nas", Kind: config.ServerKindLocal, Bucket: "my-backup-bucket-local", LocalPath: dir},
		},
	}

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	const content = "hello from the pipeline"

	onDone, results := collectTargetDone(len(cfg.Targets))

	err := uploadStagedToTargets(ctx, runEnv{identity: id}, cfg, stageTestContent(t, content), onDone, discardLogger)
	if err == nil {
		t.Fatal("uploadStagedToTargets() error = nil, want non-nil because the remote target failed")
	}

	targetErrs := results()
	if targetErrs[0] == nil {
		t.Error("uploadStagedToTargets() remote target err = nil, want non-nil")
	}

	if targetErrs[1] != nil {
		t.Errorf("uploadStagedToTargets() local target err = %v, want nil (the remote target's failure shouldn't affect it)", targetErrs[1])
	}

	got, readErr := os.ReadFile(objectstore.LocalObjectPath(cfg, &cfg.Targets[1]))
	if readErr != nil {
		t.Fatalf("reading local target's written file: %v", readErr)
	}

	if string(got) != content {
		t.Error("local target's written content does not match source")
	}
}

// TestUploadStagedToTargetsSingleAttemptOnFailure verifies that a failing
// target is attempted exactly once, with no retry, and its failure is
// reported immediately.
func TestUploadStagedToTargetsSingleAttemptOnFailure(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "always fails", http.StatusInternalServerError)
	}))
	defer srv.Close()

	id := testServerIdentity(t)
	cfg := &config.Config{
		Name:    "job-a",
		Key:     "backup.gpg",
		Targets: []config.Target{{ServerName: "always-down", Kind: config.ServerKindRemote, Endpoint: srv.URL, Bucket: "instance-a"}},
	}

	onDone, results := collectTargetDone(len(cfg.Targets))

	if err := uploadStagedToTargets(t.Context(), runEnv{identity: id}, cfg, stageTestContent(t, "hello"), onDone, discardLogger); err == nil {
		t.Fatal("uploadStagedToTargets() error = nil, want non-nil")
	}

	if got := requests.Load(); got != 1 {
		t.Errorf("requests = %d, want 1 (no retry)", got)
	}

	if targetErrs := results(); len(targetErrs) != 1 || targetErrs[0] == nil {
		t.Fatalf("uploadStagedToTargets() reported target results = %v, want [<err>]", targetErrs)
	}
}

func TestGPGEncryptArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		cfg          *config.Config
		fingerprints []string
		wantArgs     []string // exact args, in order
	}{
		{
			name: "single recipient",
			cfg: &config.Config{
				GPGBin: "gpg",
			},
			fingerprints: []string{"AAAA"},
			wantArgs: []string{
				"--batch", "--yes", "--trust-model", "always", "--force-mdc", "--encrypt",
				"--recipient", "AAAA",
			},
		},
		{
			name: "multiple recipients plus armor and homedir",
			cfg: &config.Config{
				GPGBin:     "gpg",
				Armor:      true,
				GPGHomedir: "/tmp/gnupg-test",
			},
			fingerprints: []string{"AAAA", "BBBB"},
			wantArgs: []string{
				"--batch", "--yes", "--homedir", "/tmp/gnupg-test", "--armor",
				"--trust-model", "always", "--force-mdc", "--encrypt",
				"--recipient", "AAAA", "--recipient", "BBBB",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := gpgEncryptArgs(tt.cfg, tt.fingerprints); !slices.Equal(got, tt.wantArgs) {
				t.Errorf("gpgEncryptArgs() = %v, want %v", got, tt.wantArgs)
			}
		})
	}
}

// loggedLines runs writes (each a separate Write call) through a logWriter
// and returns the "output" attribute of every line it logged, in order.
func loggedLines(t *testing.T, writes []string) []string {
	t.Helper()

	var buf strings.Builder

	log := slog.New(slog.NewTextHandler(&buf, nil))
	w := &logWriter{log: log, msg: "command stderr"}

	for _, chunk := range writes {
		n, err := w.Write([]byte(chunk))
		if err != nil {
			t.Fatalf("Write(%q): %v", chunk, err)
		}

		if n != len(chunk) {
			t.Fatalf("Write(%q) = %d, want %d", chunk, n, len(chunk))
		}
	}

	var lines []string

	for entry := range strings.SplitSeq(strings.TrimRight(buf.String(), "\n"), "\n") {
		if entry == "" {
			continue
		}

		_, after, found := strings.Cut(entry, "output=")
		if !found {
			t.Fatalf("log entry %q has no output attribute", entry)
		}

		lines = append(lines, strings.Trim(after, `"`))
	}

	return lines
}

func TestLogWriterLineBuffering(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		writes []string
		want   []string
	}{
		{
			name:   "single write, single line",
			writes: []string{"hello world\n"},
			want:   []string{"hello world"},
		},
		{
			name:   "line split across writes",
			writes: []string{"hel", "lo wor", "ld\n"},
			want:   []string{"hello world"},
		},
		{
			name:   "multiple lines in one write",
			writes: []string{"line one\nline two\n"},
			want:   []string{"line one", "line two"},
		},
		{
			name:   "no trailing newline still buffers and later completes",
			writes: []string{"partial", " line\n"},
			want:   []string{"partial line"},
		},
		{
			name:   "blank lines are dropped",
			writes: []string{"first\n\nsecond\n"},
			want:   []string{"first", "second"},
		},
		{
			name:   "CRLF line endings are trimmed",
			writes: []string{"windows line\r\n"},
			want:   []string{"windows line"},
		},
		{
			name:   "incomplete line at end is never logged",
			writes: []string{"complete\nincomplete"},
			want:   []string{"complete"},
		},
		{
			name:   "many single-byte writes reassemble a line",
			writes: []string{"a", "b", "c\n"},
			want:   []string{"abc"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := loggedLines(t, tt.writes)
			if !slices.Equal(got, tt.want) {
				t.Errorf("logged lines = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestRunPipelineStagingFailureDoesNotHang covers a staging failure (here,
// a staging dir that doesn't exist) while gpg still has more output than a
// pipe buffer holds: runPipeline must stop gpg instead of waiting on it
// forever, even with no timeout on ctx.
func TestRunPipelineStagingFailureDoesNotHang(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)

	cfg := &config.Config{
		Name:       "stage-fail",
		Sources:    []config.JobSource{{ID: "big", Cmd: "head -c 4194304 /dev/zero", Name: "big.gpg"}},
		GPGBin:     fakeGPG(t),
		StagingDir: filepath.Join(t.TempDir(), "missing"),
	}

	done := make(chan error, 1)

	go func() {
		_, _, err := runPipeline(context.Background(), runEnv{}, cfg, slog.New(slog.DiscardHandler), func(int, error) {})
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("runPipeline() succeeded, want a staging error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runPipeline() still blocked 10s after staging failed")
	}
}

// TestStartEncryptingPipelineFailureClosesFDs covers each way starting a
// source's pipeline can fail after it has begun creating pipes or
// processes: nothing of either may outlive the failed start. It counts
// every file descriptor this process has open (see assertNoFDLeak), so it
// isn't parallel.
//
//nolint:paralleltest // counts the whole process's open file descriptors
func TestStartEncryptingPipelineFailureClosesFDs(t *testing.T) {
	skipOnWindows(t) // fakeGPG is a sh script, and there's no /dev/fd

	tests := []struct {
		name    string
		cfg     func(t *testing.T) *config.Config
		src     config.Command
		wantErr string
	}{
		{
			name: "recipient names no key",
			cfg: func(t *testing.T) *config.Config {
				t.Helper()
				return &config.Config{Recipients: []string{"nobody@example.com"}, GPGBin: fakeGPG(t)}
			},
			src:     config.Command{ID: "src", Cmd: "echo hi"},
			wantErr: gpgkeys.ErrRecipient.Error(),
		},
		{
			name: "gpg fails to start",
			cfg: func(t *testing.T) *config.Config {
				t.Helper()
				return &config.Config{Recipients: []string{"unused@example.com"}, GPGBin: vanishingGPG(t)}
			},
			src:     config.Command{ID: "src", Cmd: "echo hi"},
			wantErr: "starting gpg",
		},
		{
			// A source timeout of 0 has already run out when the source
			// is started, so exec refuses to start it, after gpg has.
			name: "local source fails to start",
			cfg: func(t *testing.T) *config.Config {
				t.Helper()
				return &config.Config{Recipients: []string{"unused@example.com"}, GPGBin: fakeGPG(t)}
			},
			src:     config.Command{ID: "src", Cmd: "echo hi", TimeoutSet: true},
			wantErr: `starting command "src": context deadline exceeded`,
		},
		{
			name: "container source fails to start",
			cfg: func(t *testing.T) *config.Config {
				t.Helper()
				return &config.Config{Recipients: []string{"unused@example.com"}, GPGBin: fakeGPG(t), DockerHost: "bogus"}
			},
			src:     config.Command{ID: "src", Cmd: "echo hi", Container: "db"},
			wantErr: `docker host "bogus"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { //nolint:paralleltest // see the parent test
			assertNoFDLeak(t, func() {
				// Bounds a failed start left waiting on a gpg that never
				// sees EOF: gpg is killed once ctx ends.
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()

				src := tt.src

				_, _, _, err := startEncryptingPipeline(ctx, tt.cfg(t), &src, discardLogger)
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("startEncryptingPipeline() error = %v, want one containing %q", err, tt.wantErr)
				}

				if ctx.Err() != nil {
					t.Fatal("startEncryptingPipeline() only returned once ctx ended: gpg never saw EOF")
				}
			})
		})
	}
}

// vanishingGPG writes a stand-in gpg (see fakeGPG) that deletes itself once
// it has listed its keys: resolving recipients works, but starting it to
// encrypt then fails.
func vanishingGPG(t *testing.T) string {
	t.Helper()

	script := strings.Replace(fakeGPGScript, "exit 0", `rm -f "$0"; exit 0`, 1)
	if script == fakeGPGScript {
		t.Fatal(`fakeGPGScript no longer has an "exit 0" to hook into`)
	}

	path := filepath.Join(t.TempDir(), "gpg")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { //nolint:gosec // test script must be executable
		t.Fatal(err)
	}

	return path
}

// leakCheckRuns is how often assertNoFDLeak repeats its call, so a leak of
// even one descriptor per call stands out from unrelated noise.
const leakCheckRuns = 10

// assertNoFDLeak calls run leakCheckRuns times and fails t if this process
// then holds more file descriptors than before. One warm-up call comes
// first, since a process's first pipe also opens the runtime's poller.
// Garbage collection is off meanwhile: a leaked *os.File's finalizer
// closes it once it's collected, which would hide the leak.
func assertNoFDLeak(t *testing.T, run func()) {
	t.Helper()

	defer debug.SetGCPercent(debug.SetGCPercent(-1))

	run()

	before := openFDs(t)

	for range leakCheckRuns {
		run()
	}

	// Another test's background work may still be closing descriptors of
	// its own, so a surplus only counts once it persists.
	deadline := time.Now().Add(5 * time.Second)

	for after := openFDs(t); after > before; after = openFDs(t) {
		if time.Now().After(deadline) {
			t.Fatalf("%d file descriptors open after %d failed starts, %d before", after, leakCheckRuns, before)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// openFDs counts the file descriptors this process has open.
func openFDs(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatalf("listing open file descriptors: %v", err)
	}

	return len(entries)
}

func TestStageSourceTar(t *testing.T) {
	t.Parallel()
	skipOnWindows(t) // fakeGPG is a sh script

	root := filepath.Join(t.TempDir(), "site")
	if err := os.MkdirAll(filepath.Join(root, "logs"), 0o750); err != nil {
		t.Fatal(err)
	}

	for name, content := range map[string]string{"index.html": "<h1>hi</h1>", "logs/access.log": "noise"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{Recipients: []string{"unused@example.com"}, GPGBin: fakeGPG(t), StagingDir: t.TempDir()}

	t.Run("archives the path", func(t *testing.T) {
		t.Parallel()

		src := &config.JobSource{
			ID:   "site",
			Kind: config.CommandKindTar,
			Tar:  tarball.Options{Root: root, Exclude: []string{"logs"}},
			Name: "site.tar.gpg",
		}

		f, err := stageSource(t.Context(), cfg, src, discardLogger)
		if err != nil {
			t.Fatalf("stageSource() error: %v", err)
		}

		t.Cleanup(func() { _ = os.Remove(f.path) })

		staged, err := os.Open(f.path)
		if err != nil {
			t.Fatal(err)
		}

		defer func() { _ = staged.Close() }()

		var names []string

		for tr := tar.NewReader(staged); ; {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}

			if err != nil {
				t.Fatalf("reading staged archive: %v", err)
			}

			names = append(names, hdr.Name)
		}

		if want := []string{"site/", "site/index.html"}; !slices.Equal(names, want) {
			t.Errorf("archive entries = %v, want %v", names, want)
		}
	})

	t.Run("missing path fails the source", func(t *testing.T) {
		t.Parallel()

		src := &config.JobSource{
			ID:   "gone",
			Kind: config.CommandKindTar,
			Tar:  tarball.Options{Root: filepath.Join(root, "missing")},
			Name: "gone.tar.gpg",
		}

		f, err := stageSource(t.Context(), cfg, src, discardLogger)
		if err == nil || !strings.Contains(err.Error(), `tar command "gone"`) {
			t.Errorf("stageSource() error = %v, want it to name the tar command", err)
		}

		if f.path != "" {
			t.Errorf("staged path = %q, want none on failure", f.path)
		}
	})
}
