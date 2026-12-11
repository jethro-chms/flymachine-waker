# flymachine-waker — server (the waker)

Cloudflare Worker that wakes stopped Fly.io Machines at the times their agent
asks for, and alerts when they do not come back, go silent or report
problems. The contract is [`../DESIGN.md`](../DESIGN.md).

- `src/index.ts` — Worker: routing, auth, validation for the v1 JSON API.
- `src/machine.ts` — `Machine` Durable Object (SQLite-backed), one per
  Machine, named `<account_id>:<app>/<machine>`: state, deadlines, the alarm.
- `src/accounts.ts` — accounts in KV under `account:<sha256 hex of key>`;
  Machine index under `machine:<account_id>:<app>/<machine>`.
- `src/alerts.ts` — webhook delivery; `src/runtime.ts` — clock and outbound
  `fetch`, replaced in tests.

## Build and test

Requires Node.js 22.12+ (or 24+). This directory uses pnpm (`pnpm-lock.yaml`); `npm` works too.

```sh
npm install
npm test            # vitest in the Workers runtime (@cloudflare/vitest-plugin)
npm run typecheck   # checks worker-configuration.d.ts is current, then tsc --noEmit
```

After changing `wrangler.jsonc`, regenerate the binding types with
`npx wrangler types`.

## Configure and deploy

1. Log in: `npx wrangler login`.
2. Create the KV namespace and record its id in `wrangler.jsonc`:

   ```sh
   npx wrangler kv namespace create waker --binding KV --update-config
   ```

3. Set the admin token (used only to create accounts):

   ```sh
   openssl rand -base64 32 | tr -d '\n' | npx wrangler secret put ADMIN_TOKEN
   ```

4. Deploy: `npm run deploy`. Wrangler prints the Worker URL, e.g.
   `https://flymachine-waker.<subdomain>.workers.dev`.

### Create an account

```sh
curl -sS -X POST https://flymachine-waker.<subdomain>.workers.dev/v1/accounts \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name": "jethro", "alert_webhook_url": "https://ntfy.sh/my-topic", "allowed_wake_hosts": []}'
# 201 {"account_id": "…", "key": "…"}
```

The `key` is shown once; only its SHA-256 is stored. Give it to each app as
the Fly secret `WAKER_KEY`, with `WAKER_URL` set to the Worker URL. Later
changes: `PATCH /v1/account` with the account key, e.g.
`{"alert_webhook_url": null}` to only log alerts.

### Local development

```sh
echo 'ADMIN_TOKEN=local-dev-token' > .dev.vars
npm run dev    # http://localhost:8787, with local KV and Durable Objects
```

## Behaviour notes

Where DESIGN.md leaves room, the waker does the following:

- `account` in alert payloads is the `account_id`. Alerts are queued in the
  Durable Object and delivered by its alarm right away, so heartbeats never
  wait on a webhook. Each alert is logged; a failed delivery is logged and not
  retried.
- An alert stays outstanding until resolved, and is not sent again meanwhile:
  `wake_failed`, `not_woken` and `silent` are resolved by any heartbeat,
  `unhealthy` by a healthy one. `recovered` is sent when a heartbeat resolves
  the last outstanding alert.
- After `not_woken`, the wake is retried every 10 min whether or not the app
  answers, until a heartbeat arrives.
- Expiry counts from the last heartbeat or sleep (reads and listings do not
  count), and never falls before 30 days after a requested `wake_at`, so a
  wake scheduled more than 30 days ahead still happens.
- Wake requests do not follow redirects (a 3xx already counts as woken), and
  `wake_url` may not carry credentials or a port other than the one in the
  allowed host.
- Heartbeat, sleep and delete answer `204`; `PATCH /v1/account` answers the
  updated account; `GET /v1/machines` answers `{"machines": [...]}`. Wrong
  methods get `405`.
- Limits: `silence_after_s` and `heartbeat_within_s` are integers from 1 s to
  30 days; `problems` holds at most 100 strings of up to 200 characters;
  `alert_webhook_url` must be https.
- If the alarm handler throws, it logs and re-arms itself one minute later.
