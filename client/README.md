# flymachine-waker agent (`client/`)

A static Go binary that runs inside an app's Fly.io Machine, next to the app.
Every `WAKER_LOOP` seconds it reads the app's status, sends heartbeats to the
waker, and — when the Machine is idle and nothing is due soon — tells the
waker when to wake it and stops the Machine. See `../DESIGN.md` for the
contract.

## Build and test

Requires Go 1.24.

```sh
cd client
go vet ./...
go test ./...
CGO_ENABLED=0 go build -o flymachine-waker ./cmd/flymachine-waker
```

The binary is statically linked and embeds the time zone database, so it
runs in any Linux image (including `scratch`/distroless-style ones).

Without a checkout:

```sh
CGO_ENABLED=0 go install github.com/jethro-chms/flymachine-waker/client/cmd/flymachine-waker@<tag or commit>
```

With Nix, build a pinned commit with `buildGoModule` (`modRoot = "client"`,
`subPackages = [ "cmd/flymachine-waker" ]`, `env.CGO_ENABLED = 0`) from
`fetchFromGitHub { owner = "jethro-chms"; repo = "flymachine-waker"; … }`.

## Run it in the app's image

1. Copy the binary into the image and start it alongside the app (from the
   image's process manager, e.g. process-compose, supervisord, s6), with
   stdout going to the Machine's logs:

   ```dockerfile
   FROM golang:1.24 AS waker
   COPY client/ /src/
   RUN cd /src && CGO_ENABLED=0 go build -o /flymachine-waker ./cmd/flymachine-waker

   FROM your-app-image
   COPY --from=waker /flymachine-waker /usr/local/bin/flymachine-waker
   ```

2. In `fly.toml`, let the agent decide instead of Fly's proxy:

   ```toml
   [http_service]
     auto_stop_machines = "off"
     auto_start_machines = true
   ```

3. Give the app its waker credentials (the account key comes from the
   waker's operator):

   ```sh
   fly secrets set WAKER_URL=https://waker.example.com WAKER_KEY=<account key>
   ```

4. Set the other variables below (e.g. in `[env]` of `fly.toml`), first
   without `WAKER_SLEEP=1`: the agent then only sends heartbeats and logs what
   it *would* decide (`may sleep: … (stopping disabled)`). Turn on stopping
   with `WAKER_SLEEP=1` once that looks right.

`FLY_APP_NAME` and `FLY_MACHINE_ID` are set by Fly.io in every Machine.

The agent takes no arguments. Invalid configuration makes it exit at once
with status 2 and a message naming every bad variable. SIGTERM or SIGINT
makes it exit cleanly.

## Configuration

Durations are whole seconds.

| Variable | Default | Meaning |
|---|---|---|
| `WAKER_URL` | — | waker base URL; with `WAKER_KEY`, enables heartbeats and waking |
| `WAKER_KEY` | — | account key (a Fly secret) |
| `WAKER_SLEEP` | unset | `1` = stop the Machine when it may sleep; unset/`0` = heartbeats only |
| `WAKER_STOP` | `fly-stop` | `fly-stop`, `fly-suspend` (Machines API over `/.fly/api`, no token), or `command:<argv>` (run without a shell; must exit 0) |
| `WAKER_STATUS_CMD` | — | argv (split on whitespace, no shell) printing `{"next_due_at": RFC3339\|null, "queued": n, "running": n, "problems": [codes]}`; 30 s timeout |
| `WAKER_CRON` | — | `;`-separated 5-field cron expressions (minute hour day-of-month month day-of-week) |
| `WAKER_TZ` | `UTC` | time zone of `WAKER_CRON`, e.g. `Europe/Berlin` |
| `WAKER_LEAD` | 0 | wake this long before the next due time |
| `WAKER_HOLD` | 0 | after a cron time, stay up (busy) this long |
| `WAKER_ACTIVITY_FILE` | — | file whose mtime is the last user activity (e.g. the web server's user access log) |
| `WAKER_IDLE` | 600 | no user activity (or agent start) for this long before sleeping |
| `WAKER_MIN_UPTIME` | 120 | stay up at least this long after start |
| `WAKER_MIN_SLEEP` | 600 | don't sleep if the wake time is less than this away |
| `WAKER_LOOP` | 30 | loop interval |
| `WAKER_HEARTBEAT_EVERY` | 300 | heartbeat at least this often (and on any health change) |
| `WAKER_WAKE_URL` | `https://$FLY_APP_NAME.fly.dev/` | what the waker GETs to wake the Machine (must be https) |
| `WAKER_SILENCE_AFTER` | 3600 | awake, the waker alerts if no heartbeat for this long |
| `WAKER_HEARTBEAT_WITHIN` | 1800 | after a wake, the waker alerts if no heartbeat within this |

The Machine may sleep when the status is available, nothing is queued or
running, no cron time passed within `WAKER_HOLD`, the agent has been up
`WAKER_MIN_UPTIME`, there has been no user activity for `WAKER_IDLE`, the
wake time (next due − `WAKER_LEAD`) is at least `WAKER_MIN_SLEEP` away, and —
if anything is due — a waker is configured. With neither `WAKER_STATUS_CMD`
nor `WAKER_CRON`, nothing is ever due. Before stopping, the agent tells the
waker (`POST …/sleep`); if that fails it stays up and retries next loop.

Heartbeats are healthy when the status was read and lists no problems; an
unreadable status is reported as the problem `status_unavailable` (except
during the first `WAKER_MIN_UPTIME` after start, while the app may still be
booting).

## Examples

**Jethro** — its jobs report their own next due time:

```sh
WAKER_SLEEP=1
WAKER_STATUS_CMD="php /app/scripts/jobs.php status"
WAKER_ACTIVITY_FILE=/run/jethro/nginx/logs/nginx-user-access.log
WAKER_STOP="command:process-compose down"   # or fly-stop
```

**Invoice Ninja** — Laravel's scheduler runs hourly; wake two minutes early
and stay up five minutes after each run:

```sh
WAKER_SLEEP=1
WAKER_CRON="0 * * * *"
WAKER_LEAD=120
WAKER_HOLD=300
WAKER_ACTIVITY_FILE=/var/log/nginx/access.log   # its web server's access log
```

Both also need `WAKER_URL` and `WAKER_KEY` as Fly secrets.

## Logs

One line per decision change, heartbeat health change, or action, with an
RFC 3339 UTC timestamp:

```
2026-12-11T04:30:00Z flymachine-waker: may sleep: due at 2026-12-11T05:00:00Z, wake at 2026-12-11T04:58:00Z
2026-12-11T04:30:00Z flymachine-waker: waker told: sleeping, wake at 2026-12-11T04:58:00Z
2026-12-11T04:30:00Z flymachine-waker: stop requested (fly-stop)
```

After a successful stop request the agent stays alive until the shutdown
signals it. If the Machine is still running five minutes later, or comes
back from a suspension, the agent starts over as if freshly started.
