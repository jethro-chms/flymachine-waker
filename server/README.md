# flymachine-waker — server (the waker)

Cloudflare Worker that wakes stopped Fly.io Machines at the times their agent
asks for, and alerts when they do not come back, go silent or report
problems. The contract is [`../DESIGN.md`](../DESIGN.md).

- `cloudflare.config.ts` — the project configuration for the
  [`cf` CLI](https://developers.cloudflare.com/cf/): the Worker, its secret
  and KV binding, and the `Machine` Durable Object class.
- `src/index.ts` — Worker: routing, auth, validation for the v1 JSON API.
- `src/machine.ts` — `Machine` Durable Object (SQLite-backed), one per
  Machine, named `<account_id>:<app>/<machine>`: state, deadlines, the alarm.
  The Worker reaches it through `exports.Machine` (`ctx.exports`), so it has
  no binding of its own.
- `src/accounts.ts` — accounts in KV under `account:<sha256 hex of key>`;
  Machine index under `machine:<account_id>:<app>/<machine>`.
- `src/alerts.ts` — webhook delivery; `src/runtime.ts` — clock and outbound
  `fetch`, replaced in tests.

## Requirements

- A Cloudflare account. The Workers Free plan is enough to start; Durable
  Objects with SQLite storage and KV are available on it.
- Node.js 22.12+ (or 24+).
- The `cf` CLI. The project has it as a development dependency, so
  `npx cf …` and the `npm run` scripts work without a global install. To
  have `cf` on your `PATH` everywhere:

  ```sh
  npm install --global cf
  cf --version
  ```

  `cf` keeps its own login; it does not reuse a Wrangler login. Wrangler is
  still installed in the project, because `cf` builds this Worker with
  Wrangler's bundler, but you never run `wrangler` yourself.

This directory uses pnpm (`pnpm-lock.yaml`); `npm` works too.

## Build and test

```sh
npm install
npm test            # vitest in the Workers runtime, configured from cloudflare.config.ts
npm run typecheck   # cf workers types (writes .cloudflare/types/), then tsc --noEmit
```

## Set up (once per Cloudflare account)

All commands run in this `server/` directory.

1. **Sign in.**

   ```sh
   cf auth login        # add --no-browser over SSH; approve the link elsewhere
   cf auth whoami
   ```

   For unattended use (CI), set `CLOUDFLARE_API_TOKEN` instead, with a token
   that can edit Workers scripts and Workers KV for the account.

2. **Choose the account.** If your login can reach several accounts, record
   the one to use in `server/.env` (untracked; `cf` reads
   `CLOUDFLARE_ACCOUNT_ID` from it):

   ```sh
   cf accounts list | jq -r '.[] | "\(.id)  \(.name)"'
   echo "CLOUDFLARE_ACCOUNT_ID=<account id>" >> .env
   ```

3. **Create the KV namespace** for accounts and the Machine index, and record
   its ID in the same `.env` (read by `cloudflare.config.ts`):

   ```sh
   cf kv namespaces create --title flymachine-waker | jq -r .id
   echo "WAKER_KV_NAMESPACE_ID=<id printed above>" >> .env
   ```

   `npm run deploy` passes `--no-provision`, so a missing ID fails the deploy
   instead of silently creating a new, empty namespace.

4. **Make sure the account has a `workers.dev` subdomain** (Workers & Pages →
   your subdomain in the dashboard), or add a route or custom domain to
   `cloudflare.config.ts` later. The Worker URL is then
   `https://flymachine-waker.<subdomain>.workers.dev`.

5. **Deploy, then set the admin token** (used only to create accounts). Keep
   a copy somewhere safe, e.g. a password manager:

   ```sh
   npm run deploy      # cf deploy --no-provision; prints the Worker URL
   umask 077
   openssl rand -hex 32 > ~/.config/flymachine-waker-admin-token
   npx cf workers secrets update ADMIN_TOKEN --worker flymachine-waker \
     --type secret_text --text "$(cat ~/.config/flymachine-waker-admin-token)"
   npx cf workers secrets list --worker flymachine-waker   # shows ADMIN_TOKEN
   ```

   `cf workers secrets update` takes the value on its command line, so run
   it on a machine you trust. Uploading it with
   `cf deploy --secrets-file` instead (cf 1.0.0) deployed without error but
   the Worker then refused the token, so use `secrets update`.

6. **Create an account** for your apps (the waker's own account, not the
   Cloudflare one):

   ```sh
   WAKER_URL=https://flymachine-waker.<subdomain>.workers.dev
   ADMIN_TOKEN=<the admin token>
   curl -sS -X POST "$WAKER_URL/v1/accounts" \
     -H "Authorization: Bearer $ADMIN_TOKEN" \
     -H 'Content-Type: application/json' \
     -d '{"name": "jethro", "alert_webhook_url": "https://ntfy.sh/<your topic>"}'
   # 201 {"account_id": "…", "key": "…"}
   ```

   The `key` is shown once; the waker stores only its SHA-256. Each app gets
   it as Fly secrets, together with the Worker URL:

   ```sh
   fly secrets set -a <app> WAKER_URL="$WAKER_URL" WAKER_KEY=<key>
   ```

   Change the account later with `PATCH /v1/account` and the account key,
   e.g. `{"alert_webhook_url": null}` to only log alerts, or
   `{"allowed_wake_hosts": ["app.example.org"]}` for a wake URL outside
   `<app>.fly.dev`.

## Deploy changes

```sh
npm run deploy      # cf deploy --no-provision
```

Secrets are not part of `cloudflare.config.ts`: a deploy keeps the
`ADMIN_TOKEN` already on the Worker. To rotate it, run the
`cf workers secrets update` command from step 5 with a new value.

Check a deploy without uploading anything (no login needed):

```sh
npx cf deploy --dry-run
```

Watch the Worker's logs (alarms, wakes, alerts):

```sh
npx cf observability tail --worker flymachine-waker --all
```

## Local development

```sh
echo "ADMIN_TOKEN=$(openssl rand -hex 16)" > .dev.vars
npm run dev         # cf dev: http://localhost:8787, local KV and Durable Objects
```

`cf dev` uses local storage even when `WAKER_KV_NAMESPACE_ID` is set.
Arguments after `--` go to the development server, e.g.
`npm run dev -- --port 8799`.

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
