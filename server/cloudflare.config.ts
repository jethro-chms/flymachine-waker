import { existsSync } from "node:fs";
import { bindings, defineConfig, exports } from "cf/config";
// The cf-worker import attribute lets cf infer binding and Durable Object types.
import * as entrypoint from "./src/index.ts" with { type: "cf-worker" };

// Untracked per-deployment settings (README.md, "Set up"): cf itself reads
// CLOUDFLARE_ACCOUNT_ID from .env, and this config reads
// WAKER_KV_NAMESPACE_ID. Variables already in the environment win.
const envFile = decodeURIComponent(new URL(".env", import.meta.url).pathname);
if (existsSync(envFile)) process.loadEnvFile(envFile);

/**
 * The waker's Worker. Accounts and the Machine index live in the KV namespace
 * WAKER_KV_NAMESPACE_ID. Without it, `cf dev` and the tests use local storage,
 * and `npm run deploy` fails (--no-provision) rather than creating a fresh,
 * empty namespace.
 */
export default defineConfig({
	worker: {
		name: "flymachine-waker",
		compatibilityDate: "2026-12-01",
		entrypoint,
		observability: {
			enabled: true,
		},
		env: {
			// Bearer token for POST /v1/accounts only.
			ADMIN_TOKEN: bindings.secret(),
			KV: bindings.kv({ id: process.env.WAKER_KV_NAMESPACE_ID || undefined }),
		},
		// One Machine Durable Object per Fly Machine; the code reaches the
		// namespace through `exports.Machine` (ctx.exports), not a binding.
		exports: {
			Machine: exports.durableObject({
				storage: "sqlite",
			}),
		},
	},
});
