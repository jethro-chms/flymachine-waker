# flymachine-waker — design

Lets an app on a [Fly.io](https://fly.io) Machine that is stopped most of the
time still run work at times the app decides (scheduled jobs, recurring
invoices), and alerts when that goes wrong.

Two components:

| Component | Where it runs | Job |
|---|---|---|
| `client/` — the **agent** (Go, one static binary) | inside the app's Fly image, next to the app | decides when the Machine may stop, tells the server when to wake it, stops the Machine, sends heartbeats |
| `server/` — the **waker** (Cloudflare Worker + Durable Objects) | Cloudflare | wakes each Machine at the time its agent asked for, and alerts when a Machine does not come back, goes silent or reports problems |

Fly's own autostop cannot do this: the proxy decides idleness from inbound
HTTP traffic only (it cannot see a backup running) and never starts a
Machine at a set time. So the app sets `auto_stop_machines = "off"`,
`auto_start_machines = true`, and the agent decides instead.

```
agent (in Machine)                    waker (Cloudflare)                Fly proxy
  │ every 30 s: status, heartbeat ──▶  record heartbeat
  │ idle, nothing due soon:
  │ POST …/sleep {wake_at} ─────────▶  alarm at wake_at
  │ stop own Machine (/.fly/api)
  ·                                    alarm fires:
  ·                                    GET wake_url ───────────────────▶ starts Machine
  │ boots, heartbeat ───────────────▶  clears "expect heartbeat" deadline
```

The default wake is an ordinary HTTPS request through Fly's proxy, which
starts a stopped (or resumes a suspended) Machine. The waker therefore holds
**no Fly credentials**.

## Identity and setup

- **Account**: created once by the waker's operator (`POST /v1/accounts`,
  admin token). The response carries the **account key**, shown once; the
  waker stores only its SHA-256.
- **Per app**: one Fly secret, `WAKER_KEY` (the account key; one key can serve
  every app of the account), plus `WAKER_URL`.
- **Per Machine**: nothing. The agent identifies itself with Fly's own
  `FLY_APP_NAME` and `FLY_MACHINE_ID`; the waker creates the Machine's record
  on its first request.

## Client: the agent

### Loop

Every `WAKER_LOOP` seconds (default 30):

1. Read the **status** (below); `null` if it cannot be read.
2. Send a **heartbeat** to the waker when health changed, or every
   `WAKER_HEARTBEAT_EVERY` seconds (default 300).
3. If stopping is enabled and **may sleep** (below) says yes: send **sleep**
   to the waker; only if that succeeds, **stop** the Machine. If it fails,
   stay up and retry next loop.

### Status

`next_due` is the earliest of the status command's `next_due_at` and the next
`WAKER_CRON` time. Busy = `queued > 0 || running > 0`.

- **Status command** (`WAKER_STATUS_CMD`, optional): an argv, split on
  whitespace and run without a shell, that prints one JSON object and exits 0:

  ```json
  {"next_due_at": "2026-12-11T05:00:00Z", "queued": 0, "running": 0, "problems": []}
  ```

  `next_due_at` is RFC 3339 UTC or `null`; `problems` are short codes that
  make the heartbeat unhealthy. This is exactly Jethro's
  `php scripts/jobs.php status`. A non-zero exit, a timeout (30 s) or
  unparseable output makes the status unavailable.
- **Cron** (`WAKER_CRON`, optional): `;`-separated 5-field cron expressions
  in `WAKER_TZ` (default `UTC`), for apps whose scheduler runs at fixed times
  (Laravel's `schedule:run`, e.g. Invoice Ninja: `0 * * * *`).
  - `WAKER_LEAD` (seconds, default 0): the wake is requested this long
    **before** the next due time (from cron or the status command), so the
    app's own scheduler is up when the minute arrives.
  - `WAKER_HOLD` (seconds, default 0): after a cron time passes, stay up
    this long (busy), so the app's scheduler gets to run it.

  With neither a status command nor cron configured, nothing is ever due and
  the Machine sleeps whenever idle.

### May sleep

All must hold (as Jethro's `jobs-governor`):

- the status is available;
- not busy (queued/running, or within `WAKER_HOLD` after a cron time);
- the agent has been up at least `WAKER_MIN_UPTIME` (default 120 s);
- no user activity for `WAKER_IDLE` (default 600 s): the mtime of
  `WAKER_ACTIVITY_FILE` (e.g. the web server's access log for user requests),
  or the agent's start if unset/missing;
- `next_due` (minus `WAKER_LEAD`) is not within `WAKER_MIN_SLEEP` (default
  600 s);
- if anything is due, a waker is configured (`WAKER_URL` and `WAKER_KEY`).

`WAKER_SLEEP=1` enables stopping; otherwise the agent only sends heartbeats.

### Stopping

`WAKER_STOP` (default `fly-stop`):

- `fly-stop` / `fly-suspend`: `POST http://flaps/v1/apps/$FLY_APP_NAME/machines/$FLY_MACHINE_ID/{stop,suspend}`
  over the Machine's own `/.fly/api` Unix socket (no token needed).
- `command:<argv>`: run that argv (no shell), e.g. an image whose process
  manager must shut down cleanly first.

### Other configuration

| Variable | Default | |
|---|---|---|
| `WAKER_URL` | — | waker base URL |
| `WAKER_KEY` | — | account key |
| `WAKER_WAKE_URL` | `https://$FLY_APP_NAME.fly.dev/` | what the waker GETs to wake the Machine |
| `WAKER_SILENCE_AFTER` | 3600 | awake, alert if no heartbeat for this long |
| `WAKER_HEARTBEAT_WITHIN` | 1800 | after a wake, alert if no heartbeat within this |

Logs go to stdout, one line per decision change.

## Server: the waker

Cloudflare Worker (TypeScript). One **Durable Object per Machine**, named
`<account_id>:<app>/<machine>`, holds that Machine's state and its single
alarm (set to the earliest pending deadline). KV holds accounts (keyed by key
hash) and an index of each account's Machines.

### API (v1, JSON)

Account endpoints take `Authorization: Bearer <account key>`.

| Method and path | Body | Effect |
|---|---|---|
| `POST /v1/accounts` (admin: `Bearer <ADMIN_TOKEN>`) | `{name, alert_webhook_url?, allowed_wake_hosts?: [host]}` | creates an account; `201 {account_id, key}` |
| `GET /v1/account` | | the account (never the key) |
| `PATCH /v1/account` | `{alert_webhook_url?, allowed_wake_hosts?}` | updates it |
| `POST /v1/machines/{app}/{machine}/heartbeat` | `{healthy, problems?: [], silence_after_s?}` | records an awake heartbeat |
| `POST /v1/machines/{app}/{machine}/sleep` | `{wake_at: RFC3339 \| null, wake_url, heartbeat_within_s?}` | records that the Machine is stopping, and when to wake it |
| `GET /v1/machines/{app}/{machine}` | | the Machine's state |
| `DELETE /v1/machines/{app}/{machine}` | | forgets it |
| `GET /v1/machines` | | the account's Machines with their state |

`app` and `machine` match `^[a-z0-9][a-z0-9-]{0,62}$`. `wake_url` must be
`https`, and its host must be `<app>.fly.dev` or listed in the account's
`allowed_wake_hosts` (the waker never requests arbitrary URLs).

### Machine state and deadlines

| Event | State becomes | Deadlines |
|---|---|---|
| heartbeat | `awake` (healthy or not) | silence = now + `silence_after_s` (default 3600); wake and expect-heartbeat cleared |
| sleep, `wake_at` set | `sleeping` | wake = `wake_at`; expect-heartbeat = `wake_at` + `heartbeat_within_s` (default 1800); silence cleared |
| sleep, `wake_at` null | `sleeping` | none (nothing to wake for) |

Alarm handling:

- **wake** due: `GET wake_url` (60 s timeout). Any response below 500 counts
  as woken (the app answered); otherwise retry after 30 s, doubling to at most
  10 min, until a heartbeat arrives. Three consecutive failures send
  `wake_failed`.
- **expect-heartbeat** due without a heartbeat since the wake: send
  `not_woken` and keep retrying the wake every 10 min.
- **silence** due: send `silent`.
- A heartbeat with `healthy: false` sends `unhealthy` when the previous
  heartbeat was healthy (or there was none).
- Each alert is sent once until resolved: any heartbeat resolves
  `wake_failed`, `not_woken` and `silent`; only a healthy one resolves
  `unhealthy`. Resolving the last open alert sends `recovered`.
- No heartbeat or sleep for 30 days (and never before 30 days after a
  requested `wake_at`): send `expired` and forget the Machine.

Alerts are a `POST` of
`{"account": …, "app": …, "machine": …, "event": …, "detail": …, "at": RFC3339}`
to the account's `alert_webhook_url` (10 s timeout, logged on failure). With
no webhook set, alerts are only logged.

## Not in v0

Deliberately left out of the first version, in rough order of need:

- Waking through Fly's Machines API (`POST …/machines/{id}/start`) for apps
  without a public HTTP service. Needs a stored Fly token, narrowed with a
  `{"type":"Action","body":"C"}` caveat (start/stop/signal only) on an
  app-scoped deploy token; opt-in only.
- Email alerts (webhooks cover ntfy, Slack, healthchecks.io and similar).
- Self-service sign-up and a dashboard.
- An app-specific "next due" for Invoice Ninja (the earliest
  `recurring_invoices.next_send_date`), to wake only when an invoice is due
  instead of hourly.

## First users

- **Jethro**: `WAKER_STATUS_CMD="php /app/scripts/jobs.php status"`,
  `WAKER_ACTIVITY_FILE=/run/jethro/nginx/logs/nginx-user-access.log`,
  `WAKER_STOP="command:process-compose down"` (its entrypoint already exits 0
  after a requested shutdown) or `fly-stop`. Replaces `docker/jobs-governor.php`.
- **Invoice Ninja**: `WAKER_CRON="0 * * * *"`, `WAKER_LEAD=120`,
  `WAKER_HOLD=300`, `WAKER_ACTIVITY_FILE` = its web server's access log.
