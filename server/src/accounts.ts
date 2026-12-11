import { HttpError } from "./validate";

/** An account as stored in KV under `account:<sha256 hex of its key>`. */
export interface Account {
  account_id: string;
  name: string;
  alert_webhook_url: string | null;
  allowed_wake_hosts: string[];
  created_at: string;
}

export interface AuthenticatedAccount {
  account: Account;
  keyHash: string;
}

const encoder = new TextEncoder();

export async function sha256Hex(value: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", encoder.encode(value));
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/** 32 random bytes, base64url without padding. */
export function newAccountKey(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return btoa(String.fromCharCode(...bytes))
    .replaceAll("+", "-")
    .replaceAll("/", "_")
    .replace(/=+$/, "");
}

export const accountKvKey = (keyHash: string) => `account:${keyHash}`;
export const machineIndexPrefix = (accountId: string) => `machine:${accountId}:`;
export const machineIndexKey = (accountId: string, app: string, machine: string) =>
  `${machineIndexPrefix(accountId)}${app}/${machine}`;

export async function getAccount(kv: KVNamespace, keyHash: string): Promise<Account | null> {
  return kv.get<Account>(accountKvKey(keyHash), "json");
}

export async function putAccount(kv: KVNamespace, keyHash: string, account: Account): Promise<void> {
  await kv.put(accountKvKey(keyHash), JSON.stringify(account));
}

function bearerToken(request: Request): string | null {
  const match = /^Bearer\s+(\S+)\s*$/i.exec(request.headers.get("authorization") ?? "");
  return match?.[1] ?? null;
}

export async function requireAdmin(request: Request, env: Env): Promise<void> {
  const token = bearerToken(request);
  if (!env.ADMIN_TOKEN) console.error("ADMIN_TOKEN is not set; refusing admin requests");
  if (token === null || !env.ADMIN_TOKEN) throw new HttpError(401, "missing or invalid admin token");
  const [given, expected] = await Promise.all([
    crypto.subtle.digest("SHA-256", encoder.encode(token)),
    crypto.subtle.digest("SHA-256", encoder.encode(env.ADMIN_TOKEN)),
  ]);
  if (!crypto.subtle.timingSafeEqual(given, expected)) {
    throw new HttpError(401, "missing or invalid admin token");
  }
}

export async function requireAccount(request: Request, env: Env): Promise<AuthenticatedAccount> {
  const token = bearerToken(request);
  if (token === null) throw new HttpError(401, "missing account key");
  const keyHash = await sha256Hex(token);
  const account = await getAccount(env.KV, keyHash);
  if (account === null) throw new HttpError(401, "invalid account key");
  return { account, keyHash };
}
