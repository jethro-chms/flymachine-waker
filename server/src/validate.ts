export class HttpError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

const bad = (message: string) => new HttpError(400, message);

export const NAME_RE = /^[a-z0-9][a-z0-9-]{0,62}$/;
const HOST_RE =
  /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*(?::\d{1,5})?$/;
const RFC3339_RE = /^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2})$/;

const MAX_URL_LENGTH = 2048;
const MAX_HOSTS = 100;
const MAX_PROBLEMS = 100;
const MAX_PROBLEM_LENGTH = 200;
const MAX_NAME_LENGTH = 200;
export const MAX_SECONDS = 30 * 24 * 3600;

export type JsonObject = Record<string, unknown>;

export async function readJsonObject(request: Request): Promise<JsonObject> {
  let body: unknown;
  try {
    body = JSON.parse(await request.text());
  } catch {
    throw bad("body must be JSON");
  }
  if (typeof body !== "object" || body === null || Array.isArray(body)) {
    throw bad("body must be a JSON object");
  }
  return body as JsonObject;
}

export function checkName(value: string, field: "app" | "machine"): string {
  if (!NAME_RE.test(value)) throw bad(`${field} must match ${NAME_RE.source}`);
  return value;
}

export function parseAccountName(value: unknown): string {
  if (typeof value !== "string" || value.trim() === "" || value.length > MAX_NAME_LENGTH) {
    throw bad(`name must be a non-empty string of at most ${MAX_NAME_LENGTH} characters`);
  }
  return value;
}

/** An https URL, or null to clear it. */
export function parseWebhookUrl(value: unknown): string | null {
  if (value === null) return null;
  const url = parseHttpsUrl(value, "alert_webhook_url");
  return url.href;
}

/** Hostnames, each optionally with a port; normalised as URL.host would be. */
export function parseHostList(value: unknown): string[] {
  if (!Array.isArray(value) || value.length > MAX_HOSTS) {
    throw bad(`allowed_wake_hosts must be an array of at most ${MAX_HOSTS} hosts`);
  }
  const hosts = new Set<string>();
  for (const entry of value) {
    if (typeof entry !== "string" || !HOST_RE.test(entry.toLowerCase())) {
      throw bad(`allowed_wake_hosts: invalid host ${JSON.stringify(entry)}`);
    }
    hosts.add(new URL(`https://${entry}`).host);
  }
  return [...hosts];
}

/**
 * wake_url must be https and its host must be <app>.fly.dev or one of the
 * account's allowed_wake_hosts, so the waker never requests arbitrary URLs.
 */
export function parseWakeUrl(value: unknown, app: string, allowedHosts: readonly string[]): string {
  const url = parseHttpsUrl(value, "wake_url");
  if (url.username !== "" || url.password !== "") throw bad("wake_url must not contain credentials");
  if (url.host !== `${app}.fly.dev` && !allowedHosts.includes(url.host)) {
    throw bad(`wake_url host must be ${app}.fly.dev or one of the account's allowed_wake_hosts`);
  }
  return url.href;
}

/** An RFC 3339 timestamp (or null), as epoch milliseconds. */
export function parseTimestampOrNull(value: unknown, field: string): number | null {
  if (value === null) return null;
  const ms = typeof value === "string" && RFC3339_RE.test(value) ? Date.parse(value) : NaN;
  if (Number.isNaN(ms)) throw bad(`${field} must be an RFC 3339 timestamp or null`);
  return ms;
}

export function parseSeconds(value: unknown, field: string, fallback: number): number {
  if (value === undefined) return fallback;
  if (typeof value !== "number" || !Number.isInteger(value) || value < 1 || value > MAX_SECONDS) {
    throw bad(`${field} must be an integer between 1 and ${MAX_SECONDS}`);
  }
  return value;
}

export function parseBoolean(value: unknown, field: string): boolean {
  if (typeof value !== "boolean") throw bad(`${field} must be true or false`);
  return value;
}

export function parseProblems(value: unknown): string[] {
  if (value === undefined || value === null) return [];
  if (
    !Array.isArray(value) ||
    value.length > MAX_PROBLEMS ||
    !value.every((p) => typeof p === "string" && p.length > 0 && p.length <= MAX_PROBLEM_LENGTH)
  ) {
    throw bad(
      `problems must be an array of at most ${MAX_PROBLEMS} non-empty strings of at most ${MAX_PROBLEM_LENGTH} characters`,
    );
  }
  return value as string[];
}

function parseHttpsUrl(value: unknown, field: string): URL {
  if (typeof value !== "string" || value.length > MAX_URL_LENGTH) {
    throw bad(`${field} must be an https URL`);
  }
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    throw bad(`${field} must be an https URL`);
  }
  if (url.protocol !== "https:") throw bad(`${field} must be an https URL`);
  return url;
}
