import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    environment: "node",
    fileParallelism: false,
    globalSetup: ["./tests/global-setup.ts"],
    env: {
      DATABASE_URL: "postgres://context_broker:context_broker@localhost:54329/context_broker_test",
      CB_ADMIN_TOKEN: "cb_adm_test_token",
      CB_WORKSPACE_ID: "ws_test",
      LEASE_SWEEP_INTERVAL_MS: "600000"
    },
    testTimeout: 20000,
    hookTimeout: 30000
  }
});
