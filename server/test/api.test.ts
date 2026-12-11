import { env } from "cloudflare:workers";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { sha256Hex } from "../src/accounts";
import { ADMIN_TOKEN, api, createAccount, fakeWorld, getMachine, WEBHOOK_URL } from "./helpers";

beforeEach(() => {
  fakeWorld();
});
afterEach(() => {
  vi.restoreAllMocks();
});

describe("accounts", () => {
  it("rejects account creation without the admin token", async () => {
    const body = { name: "x" };
    expect((await api("POST", "/v1/accounts", { body })).status).toBe(401);
    expect((await api("POST", "/v1/accounts", { key: "wrong", body })).status).toBe(401);
  });

  it("creates an account, returns the key once and stores only its SHA-256", async () => {
    const res = await api("POST", "/v1/accounts", {
      key: ADMIN_TOKEN,
      body: { name: "jethro", alert_webhook_url: WEBHOOK_URL, allowed_wake_hosts: ["Example.COM", "x.test:8443"] },
    });
    expect(res.status).toBe(201);
    const { account_id, key, ...rest } = await res.json<{ account_id: string; key: string }>();
    expect(rest).toEqual({});
    expect(key).toMatch(/^[A-Za-z0-9_-]{43}$/);

    const stored = await env.KV.get(`account:${await sha256Hex(key)}`);
    expect(stored).not.toBeNull();
    expect(stored).not.toContain(key);
    const { keys } = await env.KV.list();
    expect(keys.some((k) => k.name.includes(key))).toBe(false);

    const account = await api("GET", "/v1/account", { key });
    expect(account.status).toBe(200);
    const body = await account.json();
    expect(body).toEqual({
      account_id,
      name: "jethro",
      alert_webhook_url: WEBHOOK_URL,
      allowed_wake_hosts: ["example.com", "x.test:8443"],
      created_at: "2100-01-01T00:00:00.000Z",
    });
    expect(JSON.stringify(body)).not.toContain(key);
  });

  it("validates account fields", async () => {
    const post = (body: unknown) => api("POST", "/v1/accounts", { key: ADMIN_TOKEN, body });
    expect((await post({})).status).toBe(400);
    expect((await post({ name: "x", alert_webhook_url: "http://hooks.test/" })).status).toBe(400);
    expect((await post({ name: "x", allowed_wake_hosts: ["https://example.com/"] })).status).toBe(400);
    expect((await post({ name: "x", allowed_wake_hosts: "example.com" })).status).toBe(400);
  });

  it("rejects missing and unknown account keys", async () => {
    expect((await api("GET", "/v1/account")).status).toBe(401);
    expect((await api("GET", "/v1/account", { key: "not-a-key" })).status).toBe(401);
    expect((await api("PATCH", "/v1/account", { key: "not-a-key", body: {} })).status).toBe(401);
    expect((await api("GET", "/v1/machines", { key: "not-a-key" })).status).toBe(401);
  });

  it("updates the webhook and allowed wake hosts", async () => {
    const { key } = await createAccount();
    const res = await api("PATCH", "/v1/account", {
      key,
      body: { alert_webhook_url: null, allowed_wake_hosts: ["wake.example.com"] },
    });
    expect(res.status).toBe(200);
    expect(await res.json()).toMatchObject({ alert_webhook_url: null, allowed_wake_hosts: ["wake.example.com"] });
    expect(await (await api("GET", "/v1/account", { key })).json()).toMatchObject({
      alert_webhook_url: null,
      allowed_wake_hosts: ["wake.example.com"],
    });
    expect((await api("PATCH", "/v1/account", { key, body: { alert_webhook_url: "http://x/" } })).status).toBe(400);
  });
});

describe("machine endpoints", () => {
  const heartbeat = { healthy: true };
  const sleep = { wake_at: "2100-01-01T05:00:00Z", wake_url: "https://myapp.fly.dev/" };

  it("require a valid account key", async () => {
    for (const key of [undefined, "wrong"]) {
      expect((await api("POST", "/v1/machines/myapp/m1/heartbeat", { key, body: heartbeat })).status).toBe(401);
      expect((await api("POST", "/v1/machines/myapp/m1/sleep", { key, body: sleep })).status).toBe(401);
      expect((await api("GET", "/v1/machines/myapp/m1", { key })).status).toBe(401);
      expect((await api("DELETE", "/v1/machines/myapp/m1", { key })).status).toBe(401);
    }
  });

  it("validate app and machine names", async () => {
    const { key } = await createAccount();
    for (const path of ["Bad_App/m1", "-app/m1", `${"a".repeat(64)}/m1`, "myapp/M1", "myapp/m%2F1"]) {
      const res = await api("POST", `/v1/machines/${path}/heartbeat`, { key, body: heartbeat });
      expect(res.status, path).toBe(400);
    }
    const ok = await api("POST", `/v1/machines/${"a".repeat(63)}/0-m/heartbeat`, { key, body: heartbeat });
    expect(ok.status).toBe(204);
  });

  it("validate heartbeat and sleep bodies", async () => {
    const { key } = await createAccount();
    const hb = (body: unknown) => api("POST", "/v1/machines/myapp/m1/heartbeat", { key, body });
    const sl = (body: unknown) => api("POST", "/v1/machines/myapp/m1/sleep", { key, body });
    expect((await hb({})).status).toBe(400);
    expect((await hb({ healthy: "yes" })).status).toBe(400);
    expect((await hb({ healthy: true, problems: "disk" })).status).toBe(400);
    expect((await hb({ healthy: true, silence_after_s: 0 })).status).toBe(400);
    expect((await hb({ healthy: true, silence_after_s: 1.5 })).status).toBe(400);
    expect((await sl({ wake_url: sleep.wake_url })).status).toBe(400);
    expect((await sl({ ...sleep, wake_at: "tomorrow" })).status).toBe(400);
    expect((await sl({ ...sleep, wake_at: "2100-01-01 05:00:00" })).status).toBe(400);
    expect((await sl({ ...sleep, heartbeat_within_s: -1 })).status).toBe(400);
    expect((await sl({ wake_at: null })).status).toBe(400);
    expect(
      (await api("POST", "/v1/machines/myapp/m1/sleep", { key, body: undefined })).status,
    ).toBe(400);
    // Nothing invalid was recorded.
    expect((await api("GET", "/v1/machines/myapp/m1", { key })).status).toBe(404);
  });

  it("only wake https URLs on <app>.fly.dev or an allowed host", async () => {
    const { key } = await createAccount();
    const sl = (wake_url: string) =>
      api("POST", "/v1/machines/myapp/m1/sleep", { key, body: { ...sleep, wake_url } }).then((r) => r.status);
    expect(await sl("http://myapp.fly.dev/")).toBe(400);
    expect(await sl("https://otherapp.fly.dev/")).toBe(400);
    expect(await sl("https://myapp.fly.dev.evil.test/")).toBe(400);
    expect(await sl("https://myapp.fly.dev:8443/")).toBe(400);
    expect(await sl("https://user:pw@myapp.fly.dev/")).toBe(400);
    expect(await sl("https://wake.example.com/ping")).toBe(400);
    expect(await sl("not a url")).toBe(400);
    expect(await sl("https://myapp.fly.dev/health?wake=1")).toBe(204);
    expect(await sl("https://MYAPP.fly.dev:443/")).toBe(204);

    await api("PATCH", "/v1/account", { key, body: { allowed_wake_hosts: ["wake.example.com"] } });
    expect(await sl("https://wake.example.com/ping")).toBe(204);
    expect((await getMachine(key, "myapp", "m1")).wake_url).toBe("https://wake.example.com/ping");
  });

  it("404 for unknown machines and paths, 405 for wrong methods", async () => {
    const { key } = await createAccount();
    expect((await api("GET", "/v1/machines/myapp/nope", { key })).status).toBe(404);
    expect((await api("DELETE", "/v1/machines/myapp/nope", { key })).status).toBe(404);
    expect((await api("POST", "/v1/machines/myapp/m1/explode", { key, body: {} })).status).toBe(404);
    expect((await api("GET", "/v2/account", { key })).status).toBe(404);
    expect((await api("GET", "/v1/machines/myapp/m1/heartbeat", { key })).status).toBe(405);
    expect((await api("PUT", "/v1/account", { key, body: {} })).status).toBe(405);
  });

  it("lists the account's Machines, and forgets deleted ones", async () => {
    const a = await createAccount();
    const b = await createAccount();
    await api("POST", "/v1/machines/app-b/m2/heartbeat", { key: a.key, body: { healthy: false } });
    await api("POST", "/v1/machines/app-a/m1/sleep", { key: a.key, body: { wake_at: null, wake_url: "https://app-a.fly.dev/" } });
    await api("POST", "/v1/machines/app-c/m3/heartbeat", { key: b.key, body: heartbeat });

    const list = async (key: string) => {
      const res = await api("GET", "/v1/machines", { key });
      expect(res.status).toBe(200);
      return (await res.json<{ machines: { app: string; machine: string; state: string }[] }>()).machines;
    };
    expect((await list(a.key)).map((m) => [m.app, m.machine, m.state])).toEqual([
      ["app-a", "m1", "sleeping"],
      ["app-b", "m2", "awake"],
    ]);
    expect((await list(b.key)).map((m) => m.app)).toEqual(["app-c"]);

    // Another account cannot see or delete a's Machine.
    expect((await api("GET", "/v1/machines/app-a/m1", { key: b.key })).status).toBe(404);
    expect((await api("DELETE", "/v1/machines/app-a/m1", { key: b.key })).status).toBe(404);

    expect((await api("DELETE", "/v1/machines/app-a/m1", { key: a.key })).status).toBe(204);
    expect((await api("GET", "/v1/machines/app-a/m1", { key: a.key })).status).toBe(404);
    expect((await list(a.key)).map((m) => m.app)).toEqual(["app-b"]);
  });
});
