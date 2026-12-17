# go-backup-tool

go-backup-tool runs a shell command, encrypts its output with GPG, and sends the result to one or more targets. A target is either a local directory or another go-backup-tool instance.

## Core functionality

- **Backup jobs**: each job runs one or more commands from the shared `commands:` list (its `files:`, e.g. `mysqldump … | gzip`, or a `type: tar` archive of `/srv`), one after another. Each command's output is encrypted for the configured GPG recipients (each must match exactly one usable key in the keyring, so a second key carrying a recipient's address fails the job instead of receiving its backups; name recipients by fingerprint to pin them), staged locally, and stored as one file under the backup's key (a folder, e.g. `db-<time>/dump-database.gpg`). Then every staged file is uploaded to every target independently. A failed command never reaches a target: the other files still go out and the run is reported incomplete. A failing target does not affect the others.
- **On-change jobs** (`type: on-change`): back up a directory tree file by file. Every changed file is encrypted on its own and uploaded to a directory receiver on another instance. A content hash per file and target is kept in the state database, so unchanged files are neither read again (same size and modification time) nor uploaded again (same content). Changes are picked up as they happen (`source.watch`, debounced) and by periodic full scans (`interval`).
- **Commands**: named, reusable shell commands, used as one of a job's backup files (`files:`) or as a target's `on-error`/`on-recover` hook. A `type: tar` command archives a file or directory on this machine instead (`path:`, optional `exclude:` globs and `compress: gzip`), written in-process, so no `tar` binary is needed; it can only be a backup file, not a hook. A command can run inside an already-running Docker container instead (`container:`, optionally `container-user:`). It is exec'd through the Docker socket (`docker-socket:`, else `DOCKER_HOST`, else `/var/run/docker.sock`), so no Docker CLI is needed; e.g. dump a database with the client tools in its own image.
- **Targets**
  - `local`: writes to `path/bucket/key` on the filesystem (NAS mount, external disk, …).
  - `remote`: uploads to another instance's receiver API. Each instance creates its own RSA key pair and UUID on first run and signs requests with it, so no shared secrets are needed. Per server, an https endpoint can trust a custom CA instead of the system roots, skip the hostname check, or ignore certificate errors altogether.
- **Config file or dashboard**: by default, jobs, the servers they upload to, and their `on-error`/`on-recover` commands are defined in the config file and shown read-only in the web dashboard. With `webui.job-editing: true`, admins manage them in the dashboard instead, stored in the state database (off by default, since they run shell commands on the host); the config file must then leave them out. Creating, changing or deleting them, and adding GPG keys, needs a sign-in at the SSO provider within `webui.oidc.reauth-max-age` (15 minutes by default); otherwise the dashboard asks the admin to sign in again. Dashboard changes apply without a restart: a job picks up an edit from its next run on and is only rescheduled when its interval or start time changes.
- **GPG keys**: the dashboard lists the public keys in the keyring jobs encrypt to, and admins can add ASCII-armored public keys there when `webui.job-editing` is on. Post-quantum keys with a Kyber (ML-KEM) encryption subkey work with GnuPG 2.5 or later, which the Docker image ships; an older `gpg` lists them as unable to encrypt, and the dashboard and a job's error say so.
- **Scheduling**: jobs run once, or repeat on an `interval`, optionally anchored to a `start-time` (UTC). The last successful run is stored in the state database, so missed runs are caught up once on startup. A job with `disabled: true` (or switched off in the dashboard's job editor) isn't scheduled at all: it stays on the dashboard and can still be run from there by hand.
- **State database**: SQLite by default, in a file next to the config file, or PostgreSQL (`database: {type: postgres, ...}` in the config file, as a `dsn:` or as separate host/port/user/password/dbname/sslmode fields). go-backup-tool creates the tables on startup and refuses to start if PostgreSQL can't be reached. Nothing is migrated from an existing SQLite file.
- **Retention**: objects older than a configured age (`7d`, `168h`, …) are deleted automatically, per server, target, or receiver. Only objects the tool wrote itself are ever deleted.
- **Directory receivers** (`type: directory`): store the files on-change jobs send under the path they were sent with, adding a new version only when a file's content changed (`<path>.gbtv/<version>-<sha256>.gpg`). Retention combines two rules, `keep-versions` (the newest N) and `retention` (an age): a version is deleted only once no rule keeps it, and the newest version of a file is always kept. The dashboard lists every file's versions for download.
- **Receivers**: an instance can accept backups from trusted servers, each backup a key folder with one file per command (the dashboard lists and downloads them per file). A sender with multi-file jobs needs receivers on this version or newer; older receivers reject the upload instead of mixing up the files. It can also alert when a sender stops delivering (`stale-after`). Each receiver caps the size of a single upload (`max-object-size`, 50GiB by default) and can cap its total size (`quota`); an `immutable` backup receiver never lets a sender overwrite an object it already stored. Receivers are managed by admins in the web dashboard (stored in the state database, applied without a restart); their paths are restricted to `webui.receivers-base-dir`.
- **Trusted servers**: admins register each sending instance once, by its server ID (UUID) and public key, both shown on that instance's Identity page, and then pick which trusted servers each receiver accepts. A request must be signed by an allowed server's key and carry that server's ID as its issuer, and its token is bound to that one request (method, key, body digest) and accepted only once. A rejected request is logged as a warning and recorded in the receiver log as a `reject` event, with the reason and the client's address. Replacing a server's key takes effect immediately on every receiver that allows it.
- **Central dashboard**: an instance can push its job and receiver status to another one (`Status push` in the dashboard, or `status-push:` in a settings file), which shows it read-only next to its own jobs and receivers, with a chip per instance to show or hide it. Pushes reuse a `type: remote` server's endpoint and TLS settings and are signed with the instance key, like uploads; the central instance accepts them from any of its trusted servers and keeps each one's last push in its state database. Changes arrive within seconds; an instance that stops pushing is marked offline. The central instance never connects back, so senders can sit behind NAT, and the dashboard's Content-Security-Policy still only allows its own origin.
- **Notifications and hooks**: webhook and email notifications (optionally GPG-encrypted) for job failures, stale receivers, downloads, and scheduled cron reports. Notifications and the report are managed by admins in the web dashboard (stored in the state database, applied without a restart); the SMTP server stays in the config file. `on-error` / `on-recover` shell commands can run per target.
- **Web dashboard** (optional): a React SPA embedded in the binary that shows live job, target, and receiver status, run history, logs, and file downloads. Login is via OIDC SSO, with permissions mapped from the provider's groups and OIDC back-channel logout support. Every response carries security headers: a Content-Security-Policy that only lets the dashboard load from its own origin and connect to it and the OIDC provider, `X-Content-Type-Options`, frame and referrer protection, `Cache-Control: no-store` on the API, and `Strict-Transport-Security` on HTTPS requests (directly over TLS, or as reported by a trusted reverse proxy with `webui.trust-proxy-headers`). Each client's `/api/...` requests are rate-limited, with a stricter limit on failed authentications (`webui.rate-limit`).
- **Prometheus metrics** (optional): with `metrics.listen` set in the config file, job, target, and receiver state, last run times, sizes, and durations are served on `GET /metrics` from a listener of its own (see [Prometheus metrics](#prometheus-metrics)).
- **Error reporting** (optional): with `sentry.dsn` set in the config file, error log records and panics are reported to Sentry, and the dashboard reports its own errors (to `sentry.frontend-dsn`, if set). Reported requests are stripped of query strings, headers and cookies.
- **Windows service**: on Windows, the binary can install and run itself as a service (`-service=install|start|stop|uninstall`).

## Usage

Instance-wide settings are configured in a single YAML file. See [`config.example.yaml`](config.example.yaml), which documents every option. Trusted servers, receivers, notifications, the report, log retention and the status push are managed in the web dashboard; jobs, servers and commands too, if `webui.job-editing` is on.

To keep the dashboard-managed settings in version control, or to copy them to another instance, export and import them as a settings file (format: [`settings.example.yaml`](settings.example.yaml)). Import creates or updates each entry by id, with the dashboard's validation, and never deletes anything:

```sh
go-backup-tool -config config.yaml -export-settings settings.yaml
go-backup-tool -config config.yaml -import-settings settings.yaml
```

```sh
cp config.example.yaml config.yaml
go-backup-tool -config config.yaml            # run all jobs
go-backup-tool -config config.yaml -job database  # run a single job
```

Flags: `-config`, `-job`, `-log-level` (`debug|info|warn|error`), `-export-settings`, `-import-settings`.

### Querying a running instance

With the web UI enabled, the same binary can query a running instance instead of running one:

```sh
go-backup-tool health                         # exit 0 if up and its state db is reachable, else 1
GO_BACKUP_TOOL_TOKEN=... go-backup-tool status        # jobs, targets and receivers as tables
GO_BACKUP_TOOL_TOKEN=... go-backup-tool status -json  # the same as JSON
```

The instance is found by `-url` (e.g. `http://backup.lan:8080`), else `GO_BACKUP_TOOL_URL`, else `webui.listen` from `-config` (default `config.yaml`, reached via `localhost`). `health` calls the public `GET /api/health`; `status` needs an API token from the dashboard (Settings › API tokens), passed as `GO_BACKUP_TOOL_TOKEN` (or `-token`, which other users can see in the process list). `status` exits 3 when a job, target or receiver has failed or gone stale, so it doubles as a monitoring check. The Docker image's `HEALTHCHECK` runs `health` (via `docker-healthcheck.sh`) every 30s; without the web UI there is nothing to probe, so it reports healthy. If the config file isn't `/data/config.yaml`, set `GO_BACKUP_TOOL_URL` (e.g. `http://localhost:8080`) on the container.

Upgrading to v8 from an older release: see [`CHANGELOG.md`](CHANGELOG.md) for the config sections v8.0.0 removed and how to carry them over.

### Docker

```sh
docker compose up -d
```

See [`compose.yaml`](compose.yaml). It mounts `config.yaml`, the `data/` directory, and a `keys/` directory with recipient public keys, which are imported on startup.

### Running behind a reverse proxy

The web UI and the receiver API share one plain-HTTP listener (`webui.listen`); the binary has no TLS of its own. Access tokens, download tickets, and receiver uploads all travel over that connection, so anything beyond loopback must go through a TLS-terminating reverse proxy:

- Bind the listener to loopback (`listen: "127.0.0.1:8080"`), or, in a container, publish its port on loopback only, as `compose.yaml` does, so nothing reaches it except through the proxy.
- Terminate TLS 1.2 or newer at the proxy and forward everything (`/`, `/api/...` including the `/api/live` WebSocket, and the receiver API) to the listener. Uploads can be large: raise the proxy's body size limit (e.g. nginx's `client_max_body_size`) to at least the receivers' `max-object-size`, and turn off request buffering for them.
- Set `webui.trust-proxy-headers: true` so the logs record the real client address, rate limiting applies per client rather than to the proxy, and `Strict-Transport-Security` is sent. The proxy must set `Forwarded` or `X-Forwarded-For`/`-Proto`/`-Host` itself and drop any copies the client sent.
- Point senders' `type: remote` servers at the `https://` endpoint. They require TLS 1.2 or newer and verify the certificate (`tls-ca` for a private CA).

A minimal Caddy example (Caddy sets `X-Forwarded-*` itself but passes a client's `Forwarded` header through, which go-backup-tool would prefer, so it's dropped):

```caddyfile
backup.example.com {
	reverse_proxy 127.0.0.1:8080 {
		header_up -Forwarded
	}
}
```

For Traefik, [`compose.traefik.yaml`](compose.traefik.yaml) is an override for `compose.yaml`. It routes a hostname to the container through Traefik's Docker provider instead of the loopback port, and drops the `Forwarded` header the same way: `BACKUP_HOST=backup.example.com docker compose -f compose.yaml -f compose.traefik.yaml up -d`. Its header comment lists what it expects from Traefik and from `config.yaml`.

On startup the process logs a warning when it listens beyond loopback without `trust-proxy-headers`, since that usually means plain HTTP is reachable from the network.

### Prometheus metrics

Set `metrics.listen` in the config file to serve Prometheus metrics on `GET /metrics`:

```yaml
metrics:
  listen: "127.0.0.1:9090"
```

The endpoint runs on its own plain-HTTP listener, not the web UI's, and must not share `webui.listen`'s address. While it's set, the process keeps running until it's stopped, even once every one-shot job has finished. It doesn't let the process start without jobs, though; that still needs the web UI.

**`/metrics` has no authentication.** Anyone who can reach it can read your job, server, bucket, and receiver names and their states. Keep it on loopback, or protect it with a firewall or an authenticating reverse proxy. On startup the process logs a warning when the listener is reachable beyond loopback. Inside a container it has to listen on every interface (`listen: ":9090"`) for the port to be published at all, so in Docker that warning always fires; `compose.yaml` publishes the port on loopback only.

Only this instance's own jobs and receivers are exported, not the status other instances push to it. Error text and file names never become labels.

| Metric | Labels | Meaning |
|---|---|---|
| `go_backup_tool_job_state` | `backup_job`, `kind` | Job state, as a code (below). |
| `go_backup_tool_job_enabled` | `backup_job` | 1 when the job runs on its schedule, 0 when it's `disabled`. |
| `go_backup_tool_job_last_start_timestamp_seconds` | `backup_job` | When the most recent run started. |
| `go_backup_tool_job_last_end_timestamp_seconds` | `backup_job` | When the most recent finished run ended. |
| `go_backup_tool_job_last_success_timestamp_seconds` | `backup_job` | When the most recent `ok` run ended. Tracked since this process started, not read from the state database; `incomplete` runs don't count. |
| `go_backup_tool_job_last_duration_seconds` | `backup_job` | How long the most recent finished run took. |
| `go_backup_tool_job_last_size_bytes` | `backup_job` | Encrypted size of the most recent run that reached at least one target. |
| `go_backup_tool_job_next_run_timestamp_seconds` | `backup_job` | When the next run is scheduled. Repeating jobs that aren't disabled only. |
| `go_backup_tool_job_interval_seconds` | `backup_job` | The job's `interval`. Repeating jobs that aren't disabled only, so a disabled job never counts as overdue. |
| `go_backup_tool_target_state` | `backup_job`, `server`, `bucket`, `kind` | Target state, as a code. |
| `go_backup_tool_receiver_state` | `receiver`, `kind` | Receiver state, as a code. |
| `go_backup_tool_receiver_last_received_timestamp_seconds` | `receiver` | When the receiver last handled an upload. |
| `go_backup_tool_receiver_stale` | `receiver` | 1 when the newest file is older than `stale-after`, else 0. Only with `stale-after` set. |
| `go_backup_tool_receiver_stale_after_seconds` | `receiver` | The receiver's `stale-after`. Only with `stale-after` set. |
| `go_backup_tool_build_info` | `version`, `commit`, `goversion` | Always 1. |
| `go_*`, `process_*` | | Go runtime and process metrics. |

Jobs are labeled `backup_job`, since Prometheus reserves `job` for the scrape job. State codes: `0` idle, `1` running, `2` ok, `3` incomplete (some targets or files failed), `4` failed. Timestamps are Unix seconds. A value that was never set is left out rather than reported as `0`: a job that hasn't run yet has no `last_start` series.

A plain scrape config:

```yaml
scrape_configs:
  - job_name: go-backup-tool
    static_configs:
      - targets: ["backup.lan:9090"]
```

Behind Traefik, add the optional override [`compose.traefik.metrics.yaml`](compose.traefik.metrics.yaml) (`docker compose -f compose.yaml -f compose.traefik.yaml -f compose.traefik.metrics.yaml up -d`). It serves `/metrics` on the dashboard's hostname over HTTPS, limited to the IPs in `METRICS_ALLOWED_IPS` and protected by basic auth (`METRICS_BASIC_AUTH`, from `htpasswd -nB prometheus`); both are required only with that file, and its header comment has the details:

```yaml
scrape_configs:
  - job_name: go-backup-tool
    scheme: https
    metrics_path: /metrics
    basic_auth:
      username: prometheus
      password_file: /etc/prometheus/go-backup-tool.password
    static_configs:
      - targets: ["backup.example.com"]
```

[`docs/prometheus/alerts.yaml`](docs/prometheus/alerts.yaml) has alerting rules (failed or incomplete jobs, unless they're disabled; failed targets and receivers, stale receivers, backups older than twice their interval), and [`docs/grafana/go-backup-tool.json`](docs/grafana/go-backup-tool.json) is a Grafana (11 or later) dashboard.

## Building

The dashboard is embedded with `go:embed`, so build the frontend first:

```sh
(cd frontend && npm ci && npm run build)
go build ./cmd/go-backup-tool
```

The API is described in [`openapi.yaml`](openapi.yaml).

## License

[AGPL-3.0](LICENSE)
