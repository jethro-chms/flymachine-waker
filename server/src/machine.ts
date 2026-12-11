import { DurableObject } from "cloudflare:workers";
import { getAccount, machineIndexKey } from "./accounts";
import { type AlertEvent, sendAlert } from "./alerts";
import { iso, runtime } from "./runtime";

const SECOND = 1000;
const MINUTE = 60 * SECOND;
const DAY = 24 * 60 * MINUTE;

export const DEFAULT_SILENCE_AFTER_S = 3600;
export const DEFAULT_HEARTBEAT_WITHIN_S = 1800;
export const WAKE_TIMEOUT_MS = 60 * SECOND;
export const WAKE_RETRY_FIRST_MS = 30 * SECOND;
export const WAKE_RETRY_MAX_MS = 10 * MINUTE;
/** After not_woken, the wake is retried at this fixed interval. */
export const NOT_WOKEN_RETRY_MS = 10 * MINUTE;
export const WAKE_FAILURES_BEFORE_ALERT = 3;
export const EXPIRE_AFTER_MS = 30 * DAY;
/** When alarm() fails, it re-arms itself this far ahead. */
export const ALARM_ERROR_RETRY_MS = MINUTE;

/** Alerts that stay outstanding until a heartbeat resolves them. */
type ProblemEvent = "wake_failed" | "not_woken" | "silent" | "unhealthy";

interface PendingAlert {
  id: number;
  event: AlertEvent;
  detail: string;
  at: number;
}

interface Deadlines {
  wake: number | null;
  expect_heartbeat: number | null;
  silence: number | null;
  expire: number;
}

interface MachineRecord {
  account_id: string;
  key_hash: string;
  app: string;
  machine: string;
  created_at: number;
  /** Last heartbeat or sleep request; the 30-day expiry counts from here. */
  last_request_at: number;
  /** Bumped by every heartbeat and sleep, so an alarm can tell its work was superseded. */
  generation: number;
  state: "awake" | "sleeping";
  healthy: boolean | null;
  problems: string[];
  last_heartbeat_at: number | null;
  silence_after_s: number;
  wake_url: string | null;
  wake_at: number | null;
  heartbeat_within_s: number;
  deadlines: Deadlines;
  /** Consecutive failed wake attempts. */
  wake_failures: number;
  /** Set by not_woken: retry the wake every 10 min until a heartbeat arrives. */
  wake_retry_fixed: boolean;
  last_wake: { at: number; woken: boolean; result: string } | null;
  /** Problem alerts sent and not yet resolved; each is sent once per episode. */
  outstanding: ProblemEvent[];
  /** Alerts waiting for delivery by the alarm. */
  outbox: PendingAlert[];
  next_alert_id: number;
}

export interface MachineRef {
  account_id: string;
  key_hash: string;
  app: string;
  machine: string;
}

export interface HeartbeatInput {
  healthy: boolean;
  problems: string[];
  silence_after_s: number;
}

export interface SleepInput {
  wake_at: number | null;
  wake_url: string;
  heartbeat_within_s: number;
}

export interface MachineView {
  app: string;
  machine: string;
  state: "awake" | "sleeping";
  healthy: boolean | null;
  problems: string[];
  last_heartbeat_at: string | null;
  last_request_at: string;
  created_at: string;
  silence_after_s: number;
  wake_url: string | null;
  wake_at: string | null;
  heartbeat_within_s: number;
  deadlines: {
    wake: string | null;
    expect_heartbeat: string | null;
    silence: string | null;
    expire: string;
  };
  wake_failures: number;
  last_wake: { at: string; woken: boolean; result: string } | null;
  alerts: ProblemEvent[];
}

type DeadlineKind = keyof Deadlines;
const DEADLINE_ORDER: DeadlineKind[] = ["wake", "expect_heartbeat", "silence", "expire"];

const STATE_KEY = "machine";
const isoOrNull = (ms: number | null) => (ms === null ? null : iso(ms));

export function wakeBackoffMs(consecutiveFailures: number): number {
  return Math.min(WAKE_RETRY_FIRST_MS * 2 ** Math.max(0, consecutiveFailures - 1), WAKE_RETRY_MAX_MS);
}

/**
 * One Machine: its state record and a single alarm set to its earliest
 * pending deadline (or to now, while alerts wait for delivery).
 */
export class Machine extends DurableObject<Env> {
  async heartbeat(ref: MachineRef, input: HeartbeatInput): Promise<void> {
    await this.ensureIndexed(ref);
    const now = runtime.now();
    const s = this.load() ?? newRecord(ref, now);
    const previouslyHealthy = s.healthy;
    const hadOutstanding = s.outstanding.length > 0;

    s.generation++;
    s.last_request_at = now;
    s.state = "awake";
    s.healthy = input.healthy;
    s.problems = input.problems;
    s.last_heartbeat_at = now;
    s.silence_after_s = input.silence_after_s;
    s.deadlines.silence = now + input.silence_after_s * SECOND;
    s.deadlines.wake = null;
    s.deadlines.expect_heartbeat = null;
    s.deadlines.expire = expiryFor(s);
    s.wake_failures = 0;
    s.wake_retry_fixed = false;

    // Any heartbeat shows the Machine is up and talking; only a healthy one
    // resolves `unhealthy`.
    const resolved = s.outstanding.filter((e) => e !== "unhealthy" || input.healthy);
    s.outstanding = s.outstanding.filter((e) => !resolved.includes(e));
    if (!input.healthy && previouslyHealthy !== false) {
      const problems = input.problems.length > 0 ? input.problems.join(", ") : "none reported";
      this.raise(s, "unhealthy", `heartbeat reports unhealthy; problems: ${problems}`, now);
    }
    if (hadOutstanding && s.outstanding.length === 0) {
      this.enqueue(s, "recovered", `heartbeat received; resolved: ${resolved.join(", ")}`, now);
    }

    this.save(s);
    await this.arm(s);
  }

  async sleep(ref: MachineRef, input: SleepInput): Promise<void> {
    await this.ensureIndexed(ref);
    const now = runtime.now();
    const s = this.load() ?? newRecord(ref, now);

    s.generation++;
    s.last_request_at = now;
    s.state = "sleeping";
    s.wake_url = input.wake_url;
    s.wake_at = input.wake_at;
    s.heartbeat_within_s = input.heartbeat_within_s;
    s.deadlines.silence = null;
    s.deadlines.wake = input.wake_at;
    s.deadlines.expect_heartbeat =
      input.wake_at === null ? null : input.wake_at + input.heartbeat_within_s * SECOND;
    s.deadlines.expire = expiryFor(s);
    s.wake_failures = 0;
    s.wake_retry_fixed = false;

    this.save(s);
    await this.arm(s);
  }

  view(): MachineView | null {
    const s = this.load();
    if (s === null) return null;
    return {
      app: s.app,
      machine: s.machine,
      state: s.state,
      healthy: s.healthy,
      problems: s.problems,
      last_heartbeat_at: isoOrNull(s.last_heartbeat_at),
      last_request_at: iso(s.last_request_at),
      created_at: iso(s.created_at),
      silence_after_s: s.silence_after_s,
      wake_url: s.wake_url,
      wake_at: isoOrNull(s.wake_at),
      heartbeat_within_s: s.heartbeat_within_s,
      deadlines: {
        wake: isoOrNull(s.deadlines.wake),
        expect_heartbeat: isoOrNull(s.deadlines.expect_heartbeat),
        silence: isoOrNull(s.deadlines.silence),
        expire: iso(s.deadlines.expire),
      },
      wake_failures: s.wake_failures,
      last_wake: s.last_wake && { ...s.last_wake, at: iso(s.last_wake.at) },
      alerts: s.outstanding,
    };
  }

  /** Forgets the Machine. Returns false if it was not known. */
  async forget(): Promise<boolean> {
    const s = this.load();
    if (s === null) return false;
    await this.destroy(s);
    return true;
  }

  override async alarm(): Promise<void> {
    try {
      await this.processDue();
    } catch (err) {
      // Re-arm ourselves instead of relying on the platform's limited retries.
      console.error(`alarm failed, retrying in ${ALARM_ERROR_RETRY_MS / SECOND}s: ${errorText(err)}`);
      await this.ctx.storage.setAlarm(runtime.now() + ALARM_ERROR_RETRY_MS);
    }
  }

  private async processDue(): Promise<void> {
    for (;;) {
      const s = this.load();
      if (s === null) return;
      const now = runtime.now();
      const kind = earliestDue(s.deadlines, now);
      if (kind === null) break;
      switch (kind) {
        case "wake":
          await this.wake(s);
          break;
        case "expect_heartbeat":
          s.deadlines.expect_heartbeat = null;
          this.raise(
            s,
            "not_woken",
            `no heartbeat within ${s.heartbeat_within_s}s of the wake due at ${isoOrNull(s.wake_at)}; ` +
              `retrying the wake every ${NOT_WOKEN_RETRY_MS / MINUTE} min`,
            now,
          );
          s.wake_retry_fixed = true;
          s.deadlines.wake = Math.min(s.deadlines.wake ?? Infinity, now + NOT_WOKEN_RETRY_MS);
          this.save(s);
          break;
        case "silence":
          s.deadlines.silence = null;
          this.raise(
            s,
            "silent",
            `no heartbeat for ${s.silence_after_s}s (last at ${isoOrNull(s.last_heartbeat_at)})`,
            now,
          );
          this.save(s);
          break;
        case "expire":
          if (await this.expire(s)) return;
          break;
      }
    }
    await this.deliverOutbox();
    const s = this.load();
    if (s !== null) await this.arm(s);
  }

  /** GETs wake_url; a response below 500 means the app answered. */
  private async wake(s: MachineRecord): Promise<void> {
    const generation = s.generation;
    const url = s.wake_url;
    let woken = false;
    let result: string;
    if (url === null) {
      result = "no wake_url";
    } else {
      try {
        const response = await runtime.fetch(url, {
          method: "GET",
          redirect: "manual",
          headers: { "user-agent": "flymachine-waker" },
          signal: AbortSignal.timeout(WAKE_TIMEOUT_MS),
        });
        await response.body?.cancel();
        woken = response.status < 500;
        result = `HTTP ${response.status}`;
      } catch (err) {
        result = errorText(err);
      }
    }

    // A heartbeat, sleep or delete may have arrived while the request was in
    // flight (the Machine often heartbeats before the wake request returns).
    const cur = this.load();
    if (cur === null || cur.generation !== generation || cur.deadlines.wake === null) return;
    const now = runtime.now();
    cur.last_wake = { at: now, woken, result };
    console.log(`wake ${cur.app}/${cur.machine}: ${woken ? "woken" : "failed"} (${result})`);
    if (woken) {
      cur.wake_failures = 0;
      cur.deadlines.wake = cur.wake_retry_fixed ? now + NOT_WOKEN_RETRY_MS : null;
    } else {
      cur.wake_failures++;
      if (cur.wake_failures >= WAKE_FAILURES_BEFORE_ALERT) {
        this.raise(cur, "wake_failed", `${cur.wake_failures} consecutive wake attempts failed; last: ${result}`, now);
      }
      cur.deadlines.wake = now + (cur.wake_retry_fixed ? NOT_WOKEN_RETRY_MS : wakeBackoffMs(cur.wake_failures));
    }
    this.save(cur);
  }

  /** Sends `expired` and forgets the Machine. Returns false if a request revived it meanwhile. */
  private async expire(s: MachineRecord): Promise<boolean> {
    const generation = s.generation;
    this.enqueue(
      s,
      "expired",
      `no request for ${EXPIRE_AFTER_MS / DAY} days (last at ${iso(s.last_request_at)}); forgetting the Machine`,
      runtime.now(),
    );
    this.save(s);
    await this.deliverOutbox();
    const cur = this.load();
    if (cur === null) return true;
    if (cur.generation !== generation) return false;
    await this.destroy(cur);
    return true;
  }

  private async deliverOutbox(): Promise<void> {
    const s = this.load();
    if (s === null || s.outbox.length === 0) return;
    const account = await getAccount(this.env.KV, s.key_hash);
    if (account === null) console.error(`account ${s.account_id} not found; alerts are only logged`);
    const pending = s.outbox;
    await Promise.all(
      pending.map((a) =>
        sendAlert(account?.alert_webhook_url ?? null, {
          account: s.account_id,
          app: s.app,
          machine: s.machine,
          event: a.event,
          detail: a.detail,
          at: iso(a.at),
        }),
      ),
    );
    const cur = this.load();
    if (cur === null) return;
    const sent = new Set(pending.map((a) => a.id));
    cur.outbox = cur.outbox.filter((a) => !sent.has(a.id));
    this.save(cur);
  }

  /** Sends a problem alert unless it is already outstanding. */
  private raise(s: MachineRecord, event: ProblemEvent, detail: string, now: number): void {
    if (s.outstanding.includes(event)) return;
    s.outstanding.push(event);
    this.enqueue(s, event, detail, now);
  }

  private enqueue(s: MachineRecord, event: AlertEvent, detail: string, now: number): void {
    s.outbox.push({ id: s.next_alert_id++, event, detail, at: now });
  }

  private async arm(s: MachineRecord): Promise<void> {
    let at = s.deadlines.expire;
    for (const kind of DEADLINE_ORDER) {
      const t = s.deadlines[kind];
      if (t !== null && t < at) at = t;
    }
    if (s.outbox.length > 0) at = Math.min(at, runtime.now());
    await this.ctx.storage.setAlarm(at);
  }

  private async ensureIndexed(ref: MachineRef): Promise<void> {
    if (this.load() !== null) return;
    await this.env.KV.put(machineIndexKey(ref.account_id, ref.app, ref.machine), "");
  }

  private async destroy(s: MachineRecord): Promise<void> {
    await this.env.KV.delete(machineIndexKey(s.account_id, s.app, s.machine));
    await this.ctx.storage.deleteAlarm();
    await this.ctx.storage.deleteAll();
  }

  private load(): MachineRecord | null {
    return this.ctx.storage.kv.get<MachineRecord>(STATE_KEY) ?? null;
  }

  private save(s: MachineRecord): void {
    this.ctx.storage.kv.put(STATE_KEY, s);
  }
}

function newRecord(ref: MachineRef, now: number): MachineRecord {
  return {
    account_id: ref.account_id,
    key_hash: ref.key_hash,
    app: ref.app,
    machine: ref.machine,
    created_at: now,
    last_request_at: now,
    generation: 0,
    state: "awake",
    healthy: null,
    problems: [],
    last_heartbeat_at: null,
    silence_after_s: DEFAULT_SILENCE_AFTER_S,
    wake_url: null,
    wake_at: null,
    heartbeat_within_s: DEFAULT_HEARTBEAT_WITHIN_S,
    deadlines: { wake: null, expect_heartbeat: null, silence: null, expire: now + EXPIRE_AFTER_MS },
    wake_failures: 0,
    wake_retry_fixed: false,
    last_wake: null,
    outstanding: [],
    outbox: [],
    next_alert_id: 1,
  };
}

/**
 * 30 days after the last request, but never before 30 days past a requested
 * wake, so a wake scheduled far ahead is still honoured.
 */
function expiryFor(s: MachineRecord): number {
  return Math.max(s.last_request_at, s.wake_at ?? 0) + EXPIRE_AFTER_MS;
}

function earliestDue(deadlines: Deadlines, now: number): DeadlineKind | null {
  let best: DeadlineKind | null = null;
  for (const kind of DEADLINE_ORDER) {
    const t = deadlines[kind];
    if (t !== null && t <= now && (best === null || t < (deadlines[best] as number))) best = kind;
  }
  return best;
}

function errorText(err: unknown): string {
  return err instanceof Error ? `${err.name}: ${err.message}` : String(err);
}
