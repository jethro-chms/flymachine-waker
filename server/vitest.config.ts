import { cloudflareTest } from "@cloudflare/vitest-plugin";
import { defineConfig } from "vitest/config";

export default defineConfig({
  plugins: [
    cloudflareTest({
      config: true, // cloudflare.config.ts
      miniflare: { bindings: { ADMIN_TOKEN: "test-admin-token" } },
    }),
  ],
});
