# Sub2API Upgrade Runbook

This runbook records the verified production upgrade procedure. It was first
established on 2026-07-11; since 2026-11-29 production runs as **blue-green
slots behind Caddy** (section 7). A fresh agent/session must read it before any
future upgrade.

## 1. Fixed environment facts

- Production SSH host: `goodserver`.
- Production repository: `/root/sub2api`.
- Production service: **`sub2api-slot@8091` or `sub2api-slot@8092`** (exactly one
  active). The legacy `sub2api.service` (binary `backend/sub2api-linux`, listening
  on `*:8080`) is stopped and disabled since 2026-11-29; never start or restart it
  as part of a release.
- Production Git origin: `https://github.com/whwh1233/sub2api.git`.
- Production pulls only; do not add a token or deploy key unless explicitly requested.
- Every production mutation, push, restart, deployment, or rollback is a
  separately confirmed step under `AGENTS.md`.

### Production topology (since 2026-11-29)

```text
client -> :443 (closeai.space, www, api, edge) ----------------------> Caddy
client -> :8080 -> iptables REDIRECT (sub2api-8080-redirect) -> Caddy :8093
Caddy -> (sub2api_upstream) -> 127.0.0.1:<active slot 8091|8092> -> sub2api-slot@<port>
```

- Caddy (`/etc/caddy/Caddyfile`, binary `/usr/local/lib/caddy/caddy-2.11.4`)
  terminates :443 and listens on `:8093` (h1 + h2c). Every sub2api site uses
  `reverse_proxy { import sub2api_upstream ... }`. The snippet lists ONLY the
  active slot (`to 127.0.0.1:8091` or `:8092`); no active health checks.
- Public port 8080 is kept for direct clients (for example user 665). Nothing
  listens on 8080; `sub2api-8080-redirect.service` (oneshot, enabled) adds an
  IPv4/IPv6 nat PREROUTING `REDIRECT 8080 -> 8093` for NEW connections. ufw only
  accepts 8093 when `--ctstate DNAT` (lines tagged `sub2api-d1` in
  `/etc/ufw/before.rules` and `before6.rules`), so 8093 stays closed to direct
  access. Scripts: `deploy/goodserver/d1/`.
- Slots: `systemctl` template `/etc/systemd/system/sub2api-slot@.service`
  (repo copy `deploy/goodserver/sub2api-slot@.service`), binary
  `/root/sub2api/backend/slots/<port>/sub2api-linux`, `SERVER_HOST=127.0.0.1`,
  `SERVER_PORT=<port>`, `SERVER_SHUTDOWN_TIMEOUT=600`, `TimeoutStopSec=660`,
  WorkingDirectory `/root/sub2api/backend` (shared `config.yaml` and data dir).
- Ports in use that must not be reused: 8081 docker-proxy, 8082 webmail.

## 2. Fresh production database sync

As explicitly requested on 2026-09-05, routine development and feature testing
default to a live **ten-minute sample**, preserving full schema and foundational
configuration but only recent usage/error/audit/time-series rows. Reuse this local
copy for all iterations of the same task; do not repeatedly synchronize it.
A wider time range or full historical copy requires a concrete need and explicit
user approval. A ten-minute sample is not a full production backup or evidence of
historical-data migration coverage. The required entry point remains:

```powershell
.\.local-dev\sync-prod-db-local.ps1 -StartServer
```

Production access during sync is read-only; the local `sub2api` database is disposable.
The historical full-dump benchmarks below are reference material, not the default
development workflow. Use `-FullDatabase` only when explicitly authorized.

### Proven fast transfer design

```text
pg_dump -Fd -j4 --compress=zstd:level=1
→ timestamped remote directory
→ uncompressed tar (contents are already compressed)
→ 25 MiB parts
→ at most 8 staggered SCP/SSH downloads
→ ordered local merge and SHA-256 verification
→ pg_restore -j4
```

For the roughly 3.8 GB production database, the parallel dump took 5–6 seconds,
the archive was about 373 MiB, eight-lane downloads took 42–66 seconds, and the
local restore took about 47 seconds. Four lanes took about 77 seconds. Sixteen
lanes were slower or failed intermittently.

`goodserver` uses `MaxStartups 10:30:100`; sixteen simultaneous handshakes can be
randomly rejected. Use eight lanes and stagger initial handshakes by about 300 ms.
Always merge in numeric part order and compare the original remote/local tar SHA.

The optimized remote-staging/multipart flow was proven during the release, but
`.local-dev` is Git-ignored. Inspect the actual local script before assuming all
optimizations are present. If absent, show the tooling change and obtain approval;
do not silently bypass the repository-required sync script.

## 3. Local restore and migration verification

1. Stop local test processes that can reconnect to PostgreSQL.
2. Drop and recreate only the local `sub2api` database.
3. Restore directory-format dumps with `pg_restore -j4`.
4. Start the candidate with background workers disabled.
5. Verify database size, public table count, and `schema_migrations`.

Set `SERVER_DISABLE_BACKGROUND_WORKERS=true` for the local candidate and verify
the startup log contains `Background workers disabled for local validation`.
The application must honor this flag; setting an unused environment variable is
not sufficient. In this mode, scheduled providers and plugin runtimes stay off;
prompt audit loads its configuration for admin inspection without consuming jobs.

`schema_migrations` columns are `filename`, `checksum`, and `applied_at`; there is
no `version` column. “Migrated to 173” means migration file
`173_allow_cyber_blocked_usage_request_type.sql` was applied. It does not mean
PostgreSQL version 173 or 173 tables. Migrations are forward-only; binary rollback
does not automatically reverse them.

## 4. Embedded frontend is mandatory

Do not use this as a full-stack validation command:

```text
go run ./cmd/server
```

Without the `embed` tag, `/health` can return 200 while `/` returns 404. Use:

```text
go run -tags embed ./cmd/server
```

Production builds must use `go build -tags=embed` through the official script.
A candidate passes only when all of these succeed:

- `/health`: HTTP 200.
- `/`: HTTP 200 and `Content-Type: text/html`.
- `/setup/status`: HTTP 200.
- Every JavaScript and CSS asset referenced by the HTML: HTTP 200 and non-empty.

Never declare validation complete from `/health` alone.

## 5. Official build and compressed artifact

On the Windows workstation, development caches and temporary files must stay on
D: (user instruction, 2026-09-06). Run `& .\deploy\local-dev-environment.ps1`
before manual tests; the Windows build and local database-sync scripts call it
automatically. It uses `D:\codex\.cache` on this checkout's drive for Go build and
module caches, GOPATH, lint cache, and process-local TEMP/TMP. System TEMP/TMP
settings remain unchanged. Existing cache files on C: are not deleted by this helper.

Run only from the repository root. Use the entry point for the current OS:

```powershell
.\deploy\local-build-push.ps1
```

```bash
./deploy/local-build-push.sh
```

On macOS, the script builds a native candidate and runs it against the fresh
local production database under a network sandbox that allows localhost only.
It then cross-compiles and verifies the Linux artifact. The macOS script stops
before Git staging; staging, commit, push, and deployment are separately
confirmed release steps.

The raw embedded Linux binary exceeded GitHub's 100 MiB limit. Tracked artifacts are:

```text
backend/sub2api-linux.gz
backend/sub2api-linux.sha256
```

The raw `backend/sub2api-linux` is ignored and must not be committed. The Windows
build script must build the frontend and Windows embed candidate, automatically
run it against `.local-server-prodtest` on an alternate loopback port with
background workers disabled, and apply the complete frontend gate. It then
builds Linux with `CGO_ENABLED=0` and `-tags=embed`, gzips it, records the raw
SHA, decompresses to a temporary file, and requires an exact SHA match.

Despite its historical `local-build-push.ps1` name, the script stops after local
artifact creation and verification. It must not stage, commit, push, or deploy;
those remain separately confirmed release steps under `AGENTS.md`. Linux
execution validation in Docker or the isolated `goodserver` flow in section 6
is still mandatory before deployment.

The successful 2026-07-11 raw binary was about 103.4 MiB and compressed to about
31.0 MiB. Gzip is lossless, but checksum equality alone is not an execution test.

## 6. Candidate execution tests

### Windows

Run the Windows candidate against the fresh local database on an alternate
loopback port with `SERVER_DISABLE_BACKGROUND_WORKERS=true`. Verify the complete
frontend gate in section 4. Never fall back to a config that might reference production.

### Linux locally

Use Docker Desktop Linux/x86_64 when available. Mount the gzip read-only,
decompress and verify SHA inside the container, execute it against the fresh local
database via `host.docker.internal`, use an alternate port, disable background
workers, and verify the complete frontend gate.

Minimal Alpine images require `tzdata` for `Asia/Shanghai`. An `unknown time zone`
failure is an incomplete test container, not binary corruption.

### Linux on goodserver without affecting production

Use a unique directory under:

```text
/var/tmp/sub2api-release-validation/<timestamp>/
```

Upload only gzip and checksum, decompress to a temporary candidate, verify SHA
and ELF amd64 headers, then execute for at most five seconds with a new empty data
directory, invalid database port, background workers disabled, and an unused
loopback-only high port. Do not call `systemctl` or replace the live binary.

The host has `gzip`, `sha256sum`, and `timeout`; it currently lacks `file` and
`readelf`, which are optional and must not become deployment dependencies.

## 7. Production deployment (blue-green, zero downtime, any time of day)

Low-traffic windows are no longer required. Only avoid :00–:06 of each hour,
when the scheduled backup's `pg_dump` holds the migrations advisory lock (a new
slot's migrations would queue behind it).

Normal release, after the artifact is pushed to `main` and the user confirms:

```bash
bash /root/sub2api/deploy/goodserver/bluegreen-deploy.sh status     # which slot is active
bash /root/sub2api/deploy/goodserver/bluegreen-deploy.sh deploy     # release
bash /root/sub2api/deploy/goodserver/bluegreen-deploy.sh rollback   # back to the other slot's binary
```

`deploy` does, in order, aborting with the active slot untouched on any failure:

1. Requires exactly one active slot; the other one is the target (8091 <-> 8092
   alternate; if 8092 is active the new version goes to 8091).
2. `git pull --ff-only origin main`.
3. `gzip -t`, decompress into `backend/slots/<target>/`, require the raw SHA from
   `backend/sub2api-linux.sha256`.
4. `systemctl start sub2api-slot@<target>`: the new version runs migrations
   while the old slot keeps serving.
5. Full gate on `127.0.0.1:<target>`: `/health`, `/` HTML, `/setup/status`, every
   JS/CSS asset 200 and non-empty. Gate failure stops the target.
6. `caddy_point_to <target>`: backup `/etc/caddy/Caddyfile.before-slot-*`, rewrite
   the `(sub2api_upstream)` block, `caddy validate`, `systemctl reload caddy`.
   Reload is graceful: requests already on the old slot finish there.
7. Enable the target, disable the old slot and `systemctl stop --no-block` it.
   The old slot closes its listener and drains in-flight requests for up to
   600 s (streams longer than that are cut).

`rollback` runs steps 4–7 for the other slot's existing binary (the previous
version). If the old slot is still draining, `systemctl start` waits for the
drain to finish.

Release prerequisites:

- **Migrations must stay backward compatible** with the previous version (add
  tables/columns with defaults/indexes only), because the old slot keeps running
  against the migrated database while it drains, and rollback reuses it. A
  release with destructive migrations (drop/rename/type change) needs a separate
  plan.
- Watch `pg_stat_activity` lock waits while migrations run on large tables
  (`usage_logs` is ~20 GB); usage records are written asynchronously and may be
  dropped if inserts stay blocked.
- PostgreSQL `max_connections` is 100 and each instance defaults to
  `database.max_open_conns: 256`; two instances overlap during a switch. Check
  connection count if traffic is high (not yet tuned as of 2026-11-29).

Legacy: `deploy/remote-pull-restart.sh` (restart `sub2api.service` in place) is
obsolete for goodserver and refuses to run when slot units exist. The 2026-11-29
cut-over records live in `TASK_LOG.md` (`D:\codex\myvps2`), scripts in
`deploy/goodserver/d1/` (Caddy takeover of 8080) and `deploy/goodserver/d2/`
(first switch from the legacy service).

## 8. Production completion checks

Do not call a release complete until all are freshly verified:

- Production HEAD equals the intended commit.
- Installed binary SHA equals `backend/sub2api-linux.sha256`.
- `sub2api-slot@<active>` is active/running and enabled, `Result=success`, `NRestarts=0`; the other slot is inactive/disabled; `sub2api.service` stays inactive/disabled.
- `/etc/caddy/Caddyfile` `(sub2api_upstream)` points at the active slot; public :8080 and :443 return 200.
- `/health` returns 200 repeatedly.
- `/` returns 200 HTML and its actual JS/CSS assets return 200.
- `/setup/status` reports setup complete.
- Latest migration records match the release.
- No new error-level journal entries appear after the new process starts.
- Real traffic has resumed where observable without exposing secrets or request bodies.

On 2026-07-11 the old process exited status 1 during stop, producing a transient
historical systemd failure record. The new process started the same second and
reported `Result=success`, `ExecMainStatus=0`, and `NRestarts=0`. Distinguish an
old-process shutdown record from a new-process startup failure.

## 9. Rollback and cleanup

Production backup scope (user instruction, 2026-11-29, superseding 2026-10-10):
dump the complete schema but keep table data for key business tables only. Data
of high-volume history tables (prompt audit events/jobs, `usage_logs` plus the
dependent `billing_usage_entries`, usage billing dedup, ops logs/metrics, the
scheduler outbox) is excluded with `--exclude-table-data`, never
`--exclude-table`, so every table and its constraints/indexes still restore. The
authoritative list is `backupExcludedTableData` in
`backend/internal/service/backup_service.go`. Users, balances, keys, accounts,
groups, channels, pricing, settings, payments and subscriptions remain complete.
Usage, audit and ops history are intentionally empty after restoring this backup;
do not call it an unqualified full-data backup. In November 2026 the key data was
roughly 150 MB uncompressed, versus a 427 GB database.

The October production database reached approximately 106 GiB, with audit events
accounting for about 89 GiB. Scheduled backups using the 16 GiB `/tmp` tmpfs
repeatedly failed with no space left. The server-local pre-upgrade backup excluding
audit-event data was approximately 1.42 GiB in zstd directory format. Preserve a
validated backup on disk and check staging capacity; do not rely on the old
successful-full-dump size/time benchmarks for the expanded audit history.

- The previous version stays in the other slot directory (`backend/slots/<port>/`); keep it until the next release overwrites it. `backend/sub2api-linux` is the pre-2026-11-29 legacy binary.
- Binary rollback and database rollback are separate operations.
- Do not assume old code plus the migrated primary database is a complete rollback.
- Code rollback without downtime: `bluegreen-deploy.sh rollback`.
- Cleanup is destructive and separately confirmed. List exact paths and sizes first.
- Never delete `.prev` as part of generic temporary cleanup.

## 10. Known failure signatures

- `/health` 200 but `/` 404: missing `-tags embed`.
- GitHub rejects `sub2api-linux` over 100 MiB: raw binary was staged; use the official script.
- `Host key verification failed`: verify against GitHub's official fingerprints;
  never blindly trust `ssh-keyscan` output.
- `Permission denied (publickey)` on goodserver: production has no GitHub outbound
  private key; use its configured public HTTPS origin.
- SCP lanes exit 255 at sixteen-way concurrency: return to eight staggered lanes.
- `schema_migrations.version does not exist`: query `filename` and `applied_at`.
- A release tag can contain stale embedded version metadata. The upstream
  `v0.2.0` tag still contained `0.1.185` in `backend/cmd/server/VERSION`; align this
  file with the selected release before packaging and verify the candidate's version.
