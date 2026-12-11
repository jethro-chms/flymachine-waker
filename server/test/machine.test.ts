import { env } from "cloudflare:workers";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Machine } from "../src/machine";
import { runtime } from "../src/runtime";
import {
  DAY,
  type FakeWorld,
  MINUTE,
  SECOND,
  WEBHOOK_URL,
  alarmAt,
  api,
  createAccount,
  fakeWorld,
  getMachine,
  iso,
  machineStub,
  runAlarm,
} from "./helpers";

const APP = "myapp";
const MACHINE = "e2865013c34d86";
const WAKE_URL = `https://${APP}.fly.dev/`;

let world: FakeWorld;
let account: { account_id: string; key: string };
let stub: DurableObjectStub<Machine>;

beforeEach(async () => {
  world = fakeWorld();
  account = await createAccount();
  stub = machineStub(account.account_id, APP, MACHINE);
});
afterEach(() => {
  vi.restoreAllMocks();
});

async function heartbeat(body: Record<string, unknown> = { healthy: true }) {
  const res = await api("POST", `/v1/machines/${APP}/${MACHINE}/heartbeat`, { key: account.key, body });
  expect(res.status).toBe(204);
}

async function sleep(wakeAt: number | null, extra: Record<string, unknown> = {}) {
  const res = await api("POST", `/v1/machines/${APP}/${MACHINE}/sleep`, {
    key: account.key,
    body: { wake_at: wakeAt === null ? null : iso(wakeAt), wake_url: WAKE_URL, ...extra },
  });
  expect(res.status).toBe(204);
}

const machine = () => getMachine(account.key, APP, MACHINE);
const events = () => world.alerts.map((a) => a.event);

/** Moves the clock to the scheduled alarm and runs it. */
async function fireAlarm() {
  const at = await alarmAt(stub);
  if (at === null) throw new Error("no alarm scheduled");
  world.now = Math.max(world.now, at);
  await runAlarm(stub);
}

describe("heartbeat and sleep", () => {
  it("heartbeat makes the Machine awake with a silence deadline", async () => {
    const t0 = world.now;
    await heartbeat({ healthy: true, problems: [] });
    let m = await machine();
    expect(m.state).toBe("awake");
    expect(m.healthy).toBe(true);
    expect(m.deadlines).toEqual({
      wake: null,
      expect_heartbeat: null,
      silence: iso(t0 + 3600 * SECOND),
      expire: iso(t0 + 30 * DAY),
    });
    expect(await alarmAt(stub)).toBe(t0 + 3600 * SECOND);

    world.advance(MINUTE);
    await heartbeat({ healthy: true, silence_after_s: 120 });
    m = await machine();
    expect(m.deadlines.silence).toBe(iso(t0 + MINUTE + 120 * SECOND));
    expect(await alarmAt(stub)).toBe(t0 + MINUTE + 120 * SECOND);
  });

  it("sleep with wake_at sets wake and expect-heartbeat and clears silence", async () => {
    const t0 = world.now;
    await heartbeat();
    const wakeAt = t0 + 2 * 3600 * SECOND;
    await sleep(wakeAt);
    let m = await machine();
    expect(m.state).toBe("sleeping");
    expect(m.wake_url).toBe(WAKE_URL);
    expect(m.deadlines).toEqual({
      wake: iso(wakeAt),
      expect_heartbeat: iso(wakeAt + 1800 * SECOND),
      silence: null,
      expire: iso(wakeAt + 30 * DAY),
    });
    expect(await alarmAt(stub)).toBe(wakeAt);

    await sleep(wakeAt, { heartbeat_within_s: 60 });
    m = await machine();
    expect(m.deadlines.expect_heartbeat).toBe(iso(wakeAt + 60 * SECOND));
  });

  it("sleep with wake_at null leaves nothing to wake for", async () => {
    const t0 = world.now;
    await heartbeat();
    await sleep(null);
    const m = await machine();
    expect(m.state).toBe("sleeping");
    expect(m.deadlines).toEqual({ wake: null, expect_heartbeat: null, silence: null, expire: iso(t0 + 30 * DAY) });
    expect(await alarmAt(stub)).toBe(t0 + 30 * DAY);
  });

  it("heartbeat clears wake and expect-heartbeat", async () => {
    await sleep(world.now + 3600 * SECOND);
    await heartbeat();
    const m = await machine();
    expect(m.state).toBe("awake");
    expect(m.deadlines.wake).toBeNull();
    expect(m.deadlines.expect_heartbeat).toBeNull();
    expect(m.deadlines.silence).not.toBeNull();
  });
});

describe("waking", () => {
  it("GETs wake_url when the wake is due; any response below 500 counts as woken", async () => {
    const wakeAt = world.now + 3600 * SECOND;
    await sleep(wakeAt);
    world.wakeResponse = () => 404;
    await fireAlarm();

    expect(world.wakeRequests).toEqual([{ url: WAKE_URL, method: "GET", at: wakeAt }]);
    const m = await machine();
    expect(m.last_wake).toMatchObject({ woken: true, result: "HTTP 404" });
    expect(m.deadlines.wake).toBeNull();
    expect(m.wake_failures).toBe(0);
    expect(await alarmAt(stub)).toBe(wakeAt + 1800 * SECOND);
    expect(world.alerts).toEqual([]);

    // The Machine comes up and heartbeats: nothing left to do but watch for silence.
    world.advance(MINUTE);
    await heartbeat();
    expect((await machine()).deadlines.expect_heartbeat).toBeNull();
    expect(world.alerts).toEqual([]);
  });

  it("does not follow redirects and passes a timeout signal", async () => {
    await sleep(world.now);
    await fireAlarm();
    const init = vi.mocked(runtime.fetch).mock.calls[0]?.[1];
    expect(init?.redirect).toBe("manual");
    expect(init?.signal).toBeInstanceOf(AbortSignal);
  });

  it("retries failed wakes with backoff doubling from 30 s to 10 min, sending wake_failed once", async () => {
    const wakeAt = world.now + 3600 * SECOND;
    await sleep(wakeAt, { heartbeat_within_s: 86_400 });
    let calls = 0;
    world.wakeResponse = () => (++calls % 2 === 0 ? new Error("connection refused") : 503);

    const gaps: number[] = [];
    let last = wakeAt;
    for (let i = 0; i < 8; i++) {
      await fireAlarm();
      const next = await alarmAt(stub);
      gaps.push((next as number) - last);
      last = next as number;
      if (i === 1) expect(events()).toEqual([]);
      if (i === 2) {
        // The third failure queues wake_failed; the alarm delivers it.
        expect(next).toBe(world.now + 2 * MINUTE);
        expect(events()).toEqual(["wake_failed"]);
        expect(world.alerts[0]?.detail).toContain("3 consecutive wake attempts failed");
      }
    }
    expect(world.wakeRequests).toHaveLength(8);
    expect(gaps.map((g) => g / SECOND)).toEqual([30, 60, 120, 240, 480, 600, 600, 600]);
    expect(events()).toEqual(["wake_failed"]);
    expect((await machine()).wake_failures).toBe(8);

    // A success resets the failure count; a heartbeat then resolves the alert.
    world.wakeResponse = () => 200;
    await fireAlarm();
    let m = await machine();
    expect(m.wake_failures).toBe(0);
    expect(m.deadlines.wake).toBeNull();
    await heartbeat();
    await fireAlarm();
    expect(events()).toEqual(["wake_failed", "recovered"]);
    m = await machine();
    expect(m.alerts).toEqual([]);
  });

  it("stops retrying when a heartbeat arrives while the wake request is in flight", async () => {
    await sleep(world.now);
    world.wakeResponse = () => 503;
    vi.mocked(runtime.fetch).mockImplementationOnce(async () => {
      // The Machine boots and heartbeats before the wake request returns.
      await heartbeat();
      return new Response(null, { status: 503 });
    });
    await fireAlarm();
    const m = await machine();
    expect(m.state).toBe("awake");
    expect(m.wake_failures).toBe(0);
    expect(m.deadlines.wake).toBeNull();
    expect(await alarmAt(stub)).toBe(world.now + 3600 * SECOND);
  });

  it("a failed wake does not disturb a new sleep recorded while it was in flight", async () => {
    await sleep(world.now);
    const nextWake = world.now + 6 * 3600 * SECOND;
    vi.mocked(runtime.fetch).mockImplementationOnce(async () => {
      await heartbeat();
      await sleep(nextWake);
      return new Response(null, { status: 503 });
    });
    await fireAlarm();
    const m = await machine();
    expect(m.wake_failures).toBe(0);
    expect(m.last_wake).toBeNull();
    expect(m.deadlines.wake).toBe(iso(nextWake));
    expect(await alarmAt(stub)).toBe(nextWake);
  });

  it("sends not_woken once and keeps retrying every 10 min until a heartbeat", async () => {
    const wakeAt = world.now + 3600 * SECOND;
    await sleep(wakeAt);
    await fireAlarm(); // woken (HTTP 200), but no heartbeat follows
    expect(await alarmAt(stub)).toBe(wakeAt + 1800 * SECOND);

    await fireAlarm();
    expect(events()).toEqual(["not_woken"]);
    expect(world.alerts[0]).toEqual({
      account: account.account_id,
      app: APP,
      machine: MACHINE,
      event: "not_woken",
      detail: expect.stringContaining("no heartbeat within 1800s"),
      at: iso(wakeAt + 1800 * SECOND),
    });
    const notWokenAt = world.now;
    expect(await alarmAt(stub)).toBe(notWokenAt + 10 * MINUTE);

    for (let i = 1; i <= 3; i++) {
      await fireAlarm();
      expect(world.wakeRequests.at(-1)?.at).toBe(notWokenAt + i * 10 * MINUTE);
      expect(await alarmAt(stub)).toBe(notWokenAt + (i + 1) * 10 * MINUTE);
    }
    expect(world.wakeRequests).toHaveLength(4);
    expect(events()).toEqual(["not_woken"]);

    world.advance(MINUTE);
    await heartbeat();
    await fireAlarm();
    expect(events()).toEqual(["not_woken", "recovered"]);
    const m = await machine();
    expect(m.deadlines.wake).toBeNull();
    expect(await alarmAt(stub)).toBe(world.now + 3600 * SECOND);
  });
});

describe("alerts", () => {
  it("sends silent once when heartbeats stop, and recovered on the next heartbeat", async () => {
    const t0 = world.now;
    await heartbeat();
    await fireAlarm();
    expect(world.now).toBe(t0 + 3600 * SECOND);
    expect(world.alerts).toEqual([
      {
        account: account.account_id,
        app: APP,
        machine: MACHINE,
        event: "silent",
        detail: expect.stringContaining("no heartbeat for 3600s"),
        at: iso(t0 + 3600 * SECOND),
      },
    ]);
    expect((await machine()).alerts).toEqual(["silent"]);
    expect(await alarmAt(stub)).toBe(t0 + 30 * DAY); // only expiry is left

    world.advance(DAY);
    await heartbeat();
    await fireAlarm();
    expect(events()).toEqual(["silent", "recovered"]);
  });

  it("sends unhealthy when health changes, then recovered when healthy again", async () => {
    await heartbeat({ healthy: true });
    await heartbeat({ healthy: false, problems: ["queue_stuck", "disk_full"] });
    expect(await alarmAt(stub)).toBe(world.now); // delivery is immediate
    await fireAlarm();
    expect(events()).toEqual(["unhealthy"]);
    expect(world.alerts[0]?.detail).toContain("queue_stuck, disk_full");
    let m = await machine();
    expect(m.healthy).toBe(false);
    expect(m.problems).toEqual(["queue_stuck", "disk_full"]);
    expect(m.alerts).toEqual(["unhealthy"]);

    await heartbeat({ healthy: false, problems: ["queue_stuck"] });
    expect(await alarmAt(stub)).not.toBe(world.now); // nothing new to send
    expect(events()).toEqual(["unhealthy"]);

    await heartbeat({ healthy: true });
    await fireAlarm();
    expect(events()).toEqual(["unhealthy", "recovered"]);
    m = await machine();
    expect(m.alerts).toEqual([]);

    await heartbeat({ healthy: true });
    expect(await alarmAt(stub)).not.toBe(world.now);
  });

  it("a first heartbeat that is unhealthy alerts too", async () => {
    await heartbeat({ healthy: false });
    await fireAlarm();
    expect(events()).toEqual(["unhealthy"]);
  });

  it("only logs alerts when the account has no webhook", async () => {
    await api("PATCH", "/v1/account", { key: account.key, body: { alert_webhook_url: null } });
    const log = vi.spyOn(console, "log");
    await heartbeat({ healthy: false });
    await fireAlarm();
    expect(world.alerts).toEqual([]);
    expect(runtime.fetch).not.toHaveBeenCalled();
    expect(log).toHaveBeenCalledWith(expect.stringMatching(/^alert \(no webhook set\): .*"event":"unhealthy"/));
  });

  it("logs a failed webhook delivery and does not resend it", async () => {
    world.webhookResponse = () => new Error("timed out");
    const error = vi.spyOn(console, "error");
    await heartbeat({ healthy: false });
    await fireAlarm();
    expect(error).toHaveBeenCalledWith(expect.stringMatching(/^alert webhook failed .*timed out/));
    expect(vi.mocked(runtime.fetch).mock.calls.map((c) => c[0])).toEqual([WEBHOOK_URL]);
    expect(await alarmAt(stub)).toBe(world.now + 3600 * SECOND);
  });
});

describe("expiry", () => {
  it("after 30 days without a request, sends expired and forgets the Machine", async () => {
    const t0 = world.now;
    await sleep(null);
    expect(await env.KV.get(`machine:${account.account_id}:${APP}/${MACHINE}`)).not.toBeNull();

    world.advance(29 * DAY);
    await api("GET", `/v1/machines/${APP}/${MACHINE}`, { key: account.key }); // reads do not count
    await fireAlarm();
    expect(world.now).toBe(t0 + 30 * DAY);
    expect(events()).toEqual(["expired"]);
    expect(world.alerts[0]?.at).toBe(iso(t0 + 30 * DAY));

    expect((await api("GET", `/v1/machines/${APP}/${MACHINE}`, { key: account.key })).status).toBe(404);
    expect(await env.KV.get(`machine:${account.account_id}:${APP}/${MACHINE}`)).toBeNull();
    expect(await alarmAt(stub)).toBeNull();
    const list = await (await api("GET", "/v1/machines", { key: account.key })).json();
    expect(list).toEqual({ machines: [] });
  });

  it("each heartbeat or sleep postpones expiry", async () => {
    await heartbeat();
    world.advance(20 * DAY);
    await sleep(null);
    expect((await machine()).deadlines.expire).toBe(iso(world.now + 30 * DAY));
  });

  it("a wake scheduled more than 30 days ahead still happens", async () => {
    const wakeAt = world.now + 40 * DAY;
    await sleep(wakeAt);
    expect((await machine()).deadlines.expire).toBe(iso(wakeAt + 30 * DAY));
    await fireAlarm();
    expect(world.now).toBe(wakeAt);
    expect(world.wakeRequests).toHaveLength(1);
  });
});

describe("alarm robustness", () => {
  it("re-arms itself one minute ahead when processing fails", async () => {
    await heartbeat();
    const t = world.now + 3600 * SECOND;
    world.now = t;
    vi.mocked(runtime.now).mockImplementationOnce(() => {
      throw new Error("boom");
    });
    const error = vi.spyOn(console, "error");
    await runAlarm(stub);
    expect(error).toHaveBeenCalledWith(expect.stringContaining("alarm failed"));
    expect(await alarmAt(stub)).toBe(t + MINUTE);

    world.now = t + MINUTE;
    await runAlarm(stub);
    expect(events()).toEqual(["silent"]);
  });

  it("deleting a Machine cancels its alarm", async () => {
    await heartbeat();
    expect((await api("DELETE", `/v1/machines/${APP}/${MACHINE}`, { key: account.key })).status).toBe(204);
    expect(await alarmAt(stub)).toBeNull();
  });
});
