// Package metrics exports this instance's job, target and receiver status
// as Prometheus metrics, served on GET /metrics by a listener of its own,
// apart from the web UI (see config.MetricsSettings). The endpoint has no
// auth: it relies on network isolation or an authenticating reverse proxy.
//
// The values come from the status package's read-model, read at scrape
// time (see Sources), so nothing is counted twice and a removed job or
// receiver drops out on the next scrape. A job is labeled backup_job, not
// job, which Prometheus reserves for the scrape job. Only this instance is
// exported: status pushed by peer instances is not. Error text and file
// names never become labels, which keeps cardinality low and secrets out.
package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"nilswitt.dev/go-backup-tool/internal/backup/status"
)

// namespace prefixes every metric of this package.
const namespace = "go_backup_tool"

// Sources are where the collector reads status from at scrape time.
type Sources struct {
	// Jobs returns every job's current status (status.Store.Snapshot).
	// Nil exports no job or target metrics.
	Jobs func() []status.JobSnapshot

	// Receivers returns every receiver's current status with its
	// staleness filled in (receiver.Snapshots), so stale is computed
	// exactly as the dashboard computes it. Nil exports no receiver
	// metrics.
	Receivers func() []status.ReceiverSnapshot
}

// collector is a prometheus.Collector that builds constant metrics from
// Sources on every scrape.
type collector struct {
	src Sources

	jobState        *prometheus.Desc
	jobEnabled      *prometheus.Desc
	jobLastStart    *prometheus.Desc
	jobLastEnd      *prometheus.Desc
	jobLastSuccess  *prometheus.Desc
	jobLastDuration *prometheus.Desc
	jobLastSize     *prometheus.Desc
	jobNextRun      *prometheus.Desc
	jobInterval     *prometheus.Desc

	targetState *prometheus.Desc

	receiverState        *prometheus.Desc
	receiverLastReceived *prometheus.Desc
	receiverStale        *prometheus.Desc
	receiverStaleAfter   *prometheus.Desc
}

// stateHelp is the shared tail of every *_state metric's help text.
const stateHelp = " (0=idle, 1=running, 2=ok, 3=incomplete, 4=failed)."

func newCollector(src Sources) *collector {
	jobLabel := []string{"backup_job"}
	receiverLabel := []string{"receiver"}

	return &collector{
		src: src,

		jobState: newDesc("job_state", "Job state"+stateHelp, "backup_job", "kind"),
		jobEnabled: newDesc("job_enabled",
			"1 when the job runs on its own schedule, 0 when it's disabled and runs only when started by hand.", jobLabel...),
		jobLastStart: newDesc("job_last_start_timestamp_seconds",
			"When the job's most recent run started, as a Unix timestamp.", jobLabel...),
		jobLastEnd: newDesc("job_last_end_timestamp_seconds",
			"When the job's most recent finished run ended, as a Unix timestamp.", jobLabel...),
		jobLastSuccess: newDesc("job_last_success_timestamp_seconds",
			"When the job's most recent ok run ended, as a Unix timestamp. Tracked since this process started; incomplete runs don't count.",
			jobLabel...),
		jobLastDuration: newDesc("job_last_duration_seconds",
			"How long the job's most recent finished run took.", jobLabel...),
		jobLastSize: newDesc("job_last_size_bytes",
			"Encrypted size of the job's most recent run that reached at least one target.", jobLabel...),
		jobNextRun: newDesc("job_next_run_timestamp_seconds",
			"When the job's next run is scheduled, as a Unix timestamp. Only for repeating jobs that aren't disabled.", jobLabel...),
		jobInterval: newDesc("job_interval_seconds",
			"The job's interval. Only for repeating jobs that aren't disabled.", jobLabel...),

		targetState: newDesc("target_state", "Job target state"+stateHelp, "backup_job", "server", "bucket", "kind"),

		receiverState: newDesc("receiver_state", "Receiver state"+stateHelp, "receiver", "kind"),
		receiverLastReceived: newDesc("receiver_last_received_timestamp_seconds",
			"When the receiver last handled an upload, as a Unix timestamp.", receiverLabel...),
		receiverStale: newDesc("receiver_stale",
			"1 when the receiver's most recent file is older than its stale-after, else 0. Only for receivers with stale-after set.",
			receiverLabel...),
		receiverStaleAfter: newDesc("receiver_stale_after_seconds",
			"The receiver's stale-after. Only for receivers with stale-after set.", receiverLabel...),
	}
}

// newDesc describes the metric go_backup_tool_<name> with variable labels.
func newDesc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc(prometheus.BuildFQName(namespace, "", name), help, labels, nil)
}

// Describe implements prometheus.Collector.
func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{
		c.jobState, c.jobEnabled, c.jobLastStart, c.jobLastEnd, c.jobLastSuccess,
		c.jobLastDuration, c.jobLastSize, c.jobNextRun, c.jobInterval,
		c.targetState,
		c.receiverState, c.receiverLastReceived, c.receiverStale, c.receiverStaleAfter,
	} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (c *collector) Collect(ch chan<- prometheus.Metric) {
	if c.src.Jobs != nil {
		for _, j := range c.src.Jobs() {
			c.collectJob(ch, j)
		}
	}

	if c.src.Receivers != nil {
		for _, r := range c.src.Receivers() {
			c.collectReceiver(ch, r)
		}
	}
}

// collectJob sends j's metrics and its targets'. A value that was never
// set (a timestamp, or the duration and size of a job that hasn't finished
// a run) is left out rather than sent as 0. A disabled job has no interval
// or next run, since it isn't expected to run: that keeps it out of alerts
// on overdue backups.
func (c *collector) collectJob(ch chan<- prometheus.Metric, j status.JobSnapshot) {
	if code, ok := stateCode(j.State); ok {
		gauge(ch, c.jobState, code, j.Name, j.Kind)
	}

	enabled := 1.0
	if j.Disabled {
		enabled = 0
	}

	gauge(ch, c.jobEnabled, enabled, j.Name)

	timestamp(ch, c.jobLastStart, j.LastStart, j.Name)
	timestamp(ch, c.jobLastEnd, j.LastEnd, j.Name)
	timestamp(ch, c.jobLastSuccess, j.LastSuccess, j.Name)

	if !j.LastEnd.IsZero() {
		gauge(ch, c.jobLastDuration, j.LastDuration.Seconds(), j.Name)
	}

	// Size is set together with SizeBytes, so it tells a recorded size
	// of 0 apart from none recorded yet.
	if j.Size != "" {
		gauge(ch, c.jobLastSize, float64(j.SizeBytes), j.Name)
	}

	if j.IntervalDuration > 0 && !j.Disabled {
		gauge(ch, c.jobInterval, j.IntervalDuration.Seconds(), j.Name)
		timestamp(ch, c.jobNextRun, j.NextRun, j.Name)
	}

	for _, t := range j.Targets {
		if code, ok := stateCode(t.State); ok {
			gauge(ch, c.targetState, code, j.Name, t.Server, t.Bucket, t.Kind)
		}
	}
}

// collectReceiver sends r's metrics; the stale ones only when r has a
// stale-after.
func (c *collector) collectReceiver(ch chan<- prometheus.Metric, r status.ReceiverSnapshot) {
	if code, ok := stateCode(r.State); ok {
		gauge(ch, c.receiverState, code, r.ID, r.Kind)
	}

	timestamp(ch, c.receiverLastReceived, r.LastSeen, r.ID)

	if r.StaleAfterDuration > 0 {
		stale := 0.0
		if r.Stale {
			stale = 1
		}

		gauge(ch, c.receiverStale, stale, r.ID)
		gauge(ch, c.receiverStaleAfter, r.StaleAfterDuration.Seconds(), r.ID)
	}
}

// timestamp sends t as a Unix-seconds gauge, or nothing when t is zero.
func timestamp(ch chan<- prometheus.Metric, desc *prometheus.Desc, t time.Time, labels ...string) {
	if t.IsZero() {
		return
	}

	gauge(ch, desc, float64(t.UnixNano())/float64(time.Second), labels...)
}

// gauge sends one gauge sample. A label value the exposition format can't
// carry (it isn't valid UTF-8) becomes an invalid metric, which the HTTP
// handler logs and skips, rather than a panic in the middle of a scrape.
func gauge(ch chan<- prometheus.Metric, desc *prometheus.Desc, value float64, labels ...string) {
	m, err := prometheus.NewConstMetric(desc, prometheus.GaugeValue, value, labels...)
	if err != nil {
		m = prometheus.NewInvalidMetric(desc, err)
	}

	ch <- m
}
