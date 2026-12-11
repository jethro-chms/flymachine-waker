import { runDurableObjectAlarm, runInDurableObject } from "cloudflare:test";
import { env, exports } from "cloudflare:workers";
import { vi } from "vitest";
import type { Alert } from "../src/alerts";
import type { Machine } from "../src/machine";
import { runtime } from "../src/runtime";

export const ADMIN_TOKEN = "test-admin-token";
export const WEBHOOK_URL = "https://hooks.test/alerts";
export const SECOND = 1000;
export const MINUTE = 60 * SECOND;
export const DAY = 24 * 60 * MINUTE;

/**
 * Fake clock and outbound network. The clock starts far in the future so
 * alarms never fire on their own; tests run them with runAlarm().
 */
export interface FakeWorld {
  now: number;
  alerts: Alert[];
  wakeRequests: { url: string; method: string; at: number }[];
  /** Answers wake requests: a status code, or an Error to throw. */
  wakeResponse: () => number | Error;
  /** Answers webhook POSTs: a status code, or an Error to throw. */
  webhookResponse: () => number | Error;
  advance(ms: number): void;
}

export function fakeWorld(): FakeWorld {
  const world: FakeWorld = {
    now: Date.UTC(2100, 0, 1),
    alerts: [],
    wakeRequests: [],
    wakeResponse: () => 200,
    webhookResponse: () => 200,
    advance(ms: number) {
      world.now += ms;
    },
  };
  vi.spyOn(runtime, "now").mockImplementation(() => world.now);
  vi.spyOn(runtime, "fetch").mockImplementation(async (url, init) => {
    const answer = url === WEBHOOK_URL ? world.webhookResponse() : world.wakeResponse();
    if (url === WEBHOOK_URL) world.alerts.push(JSON.parse(init.body as string) as Alert);
    else world.wakeRequests.push({ url, method: init.method ?? "GET", at: world.now });
    if (answer instanceof Error) throw answer;
    return new Response(null, { status: answer });
  });
  return world;
}

export async function api(
  method: string,
  path: string,
  options: { key?: string; body?: unknown } = {},
): Promise<Response> {
  const headers = new Headers();
  if (options.key !== undefined) headers.set("authorization", `Bearer ${options.key}`);
  return exports.default.fetch(
    new Request(`https://waker.test${path}`, {
      method,
      headers,
      body: options.body === undefined ? undefined : JSON.stringify(options.body),
    }),
  );
}

export async function createAccount(
  fields: { alert_webhook_url?: string | null; allowed_wake_hosts?: string[] } = { alert_webhook_url: WEBHOOK_URL },
): Promise<{ account_id: string; key: string }> {
  const res = await api("POST", "/v1/accounts", { key: ADMIN_TOKEN, body: { name: "test", ...fields } });
  if (res.status !== 201) throw new Error(`account creation failed: ${res.status} ${await res.text()}`);
  return res.json();
}

export function machineStub(accountId: string, app: string, machine: string): DurableObjectStub<Machine> {
  return exports.Machine.getByName(`${accountId}:${app}/${machine}`);
}

export async function alarmAt(stub: DurableObjectStub): Promise<number | null> {
  return runInDurableObject(stub, (_instance, state) => state.storage.getAlarm());
}

export async function runAlarm(stub: DurableObjectStub): Promise<void> {
  if (!(await runDurableObjectAlarm(stub))) throw new Error("no alarm was scheduled");
}

export async function getMachine(key: string, app: string, machine: string) {
  const res = await api("GET", `/v1/machines/${app}/${machine}`, { key });
  if (res.status !== 200) throw new Error(`GET machine: ${res.status}`);
  return res.json<{
    state: string;
    healthy: boolean | null;
    problems: string[];
    wake_url: string | null;
    wake_failures: number;
    last_wake: { woken: boolean; result: string } | null;
    alerts: string[];
    deadlines: { wake: string | null; expect_heartbeat: string | null; silence: string | null; expire: string };
  }>();
}

export const iso = (ms: number) => new Date(ms).toISOString();
