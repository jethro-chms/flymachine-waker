import { exports } from "cloudflare:workers";
import {
  type Account,
  type AuthenticatedAccount,
  machineIndexPrefix,
  newAccountKey,
  putAccount,
  requireAccount,
  requireAdmin,
  sha256Hex,
} from "./accounts";
import { DEFAULT_HEARTBEAT_WITHIN_S, DEFAULT_SILENCE_AFTER_S } from "./machine";
import { iso, runtime } from "./runtime";
import {
  HttpError,
  checkName,
  parseAccountName,
  parseBoolean,
  parseHostList,
  parseProblems,
  parseSeconds,
  parseTimestampOrNull,
  parseWakeUrl,
  parseWebhookUrl,
  readJsonObject,
} from "./validate";

export { Machine } from "./machine";

export default {
  async fetch(request, env): Promise<Response> {
    try {
      return await route(request, env);
    } catch (err) {
      if (err instanceof HttpError) return json({ error: err.message }, err.status);
      console.error(`internal error on ${request.method} ${new URL(request.url).pathname}:`, err);
      return json({ error: "internal error" }, 500);
    }
  },
} satisfies ExportedHandler<Env>;

async function route(request: Request, env: Env): Promise<Response> {
  const parts = new URL(request.url).pathname.split("/").slice(1);
  const method = request.method;
  if (parts[0] !== "v1") throw new HttpError(404, "not found");

  if (parts.length === 2 && parts[1] === "accounts") {
    allow(method, ["POST"]);
    return createAccount(request, env);
  }
  if (parts.length === 2 && parts[1] === "account") {
    allow(method, ["GET", "PATCH"]);
    const auth = await requireAccount(request, env);
    return method === "GET" ? json(auth.account) : updateAccount(request, env, auth);
  }
  if (parts.length === 2 && parts[1] === "machines") {
    allow(method, ["GET"]);
    return listMachines(env, await requireAccount(request, env));
  }
  if (parts[1] === "machines" && (parts.length === 4 || parts.length === 5)) {
    const action = parts[4];
    if (action !== undefined && action !== "heartbeat" && action !== "sleep") {
      throw new HttpError(404, "not found");
    }
    allow(method, action === undefined ? ["GET", "DELETE"] : ["POST"]);
    const auth = await requireAccount(request, env);
    const app = checkName(parts[2] as string, "app");
    const machine = checkName(parts[3] as string, "machine");
    const stub = machineStub(auth.account.account_id, app, machine);
    const ref = { account_id: auth.account.account_id, key_hash: auth.keyHash, app, machine };

    if (action === "heartbeat") {
      const body = await readJsonObject(request);
      await stub.heartbeat(ref, {
        healthy: parseBoolean(body.healthy, "healthy"),
        problems: parseProblems(body.problems),
        silence_after_s: parseSeconds(body.silence_after_s, "silence_after_s", DEFAULT_SILENCE_AFTER_S),
      });
      return new Response(null, { status: 204 });
    }
    if (action === "sleep") {
      const body = await readJsonObject(request);
      if (!("wake_at" in body)) throw new HttpError(400, "wake_at is required (RFC 3339 timestamp or null)");
      await stub.sleep(ref, {
        wake_at: parseTimestampOrNull(body.wake_at, "wake_at"),
        wake_url: parseWakeUrl(body.wake_url, app, auth.account.allowed_wake_hosts),
        heartbeat_within_s: parseSeconds(body.heartbeat_within_s, "heartbeat_within_s", DEFAULT_HEARTBEAT_WITHIN_S),
      });
      return new Response(null, { status: 204 });
    }
    if (method === "GET") {
      const view = await stub.view();
      if (view === null) throw new HttpError(404, "unknown machine");
      return json(view);
    }
    if (!(await stub.forget())) throw new HttpError(404, "unknown machine");
    return new Response(null, { status: 204 });
  }
  throw new HttpError(404, "not found");
}

async function createAccount(request: Request, env: Env): Promise<Response> {
  await requireAdmin(request, env);
  const body = await readJsonObject(request);
  const account: Account = {
    account_id: crypto.randomUUID(),
    name: parseAccountName(body.name),
    alert_webhook_url: body.alert_webhook_url === undefined ? null : parseWebhookUrl(body.alert_webhook_url),
    allowed_wake_hosts: body.allowed_wake_hosts === undefined ? [] : parseHostList(body.allowed_wake_hosts),
    created_at: iso(runtime.now()),
  };
  const key = newAccountKey();
  await putAccount(env.KV, await sha256Hex(key), account);
  return json({ account_id: account.account_id, key }, 201);
}

async function updateAccount(request: Request, env: Env, { account, keyHash }: AuthenticatedAccount) {
  const body = await readJsonObject(request);
  const updated: Account = {
    ...account,
    alert_webhook_url:
      body.alert_webhook_url === undefined ? account.alert_webhook_url : parseWebhookUrl(body.alert_webhook_url),
    allowed_wake_hosts:
      body.allowed_wake_hosts === undefined ? account.allowed_wake_hosts : parseHostList(body.allowed_wake_hosts),
  };
  await putAccount(env.KV, keyHash, updated);
  return json(updated);
}

async function listMachines(env: Env, { account }: AuthenticatedAccount): Promise<Response> {
  const prefix = machineIndexPrefix(account.account_id);
  const names: string[] = [];
  let cursor: string | undefined;
  do {
    const page = await env.KV.list({ prefix, cursor });
    names.push(...page.keys.map((k) => k.name.slice(prefix.length)));
    cursor = page.list_complete ? undefined : page.cursor;
  } while (cursor !== undefined);

  const views = await Promise.all(
    names.map((name) => {
      const [app = "", machine = ""] = name.split("/");
      return machineStub(account.account_id, app, machine).view();
    }),
  );
  return json({ machines: views.filter((v) => v !== null) });
}

function machineStub(accountId: string, app: string, machine: string) {
  return exports.Machine.getByName(`${accountId}:${app}/${machine}`);
}

function allow(method: string, methods: string[]): void {
  if (!methods.includes(method)) {
    throw new HttpError(405, `method not allowed; use ${methods.join(" or ")}`);
  }
}

function json(body: unknown, status = 200): Response {
  return Response.json(body, { status });
}
