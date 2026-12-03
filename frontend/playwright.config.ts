import { defineConfig, devices } from "playwright/test";

// Must be exactly this origin: the backend allows only http://localhost:3000 by default.
const APP_URL = "http://localhost:3000";

export default defineConfig({
  testDir: "e2e",
  timeout: 120_000,
  expect: { timeout: 60_000 },
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["github"], ["list"]] : "list",
  use: {
    baseURL: APP_URL,
    trace: "on-first-retry",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: {
    // CI builds in its own workflow step; locally build first so the run is self-contained.
    command: process.env.CI ? "npm run start" : "npm run build && npm run start",
    url: APP_URL,
    reuseExistingServer: !process.env.CI,
    timeout: 180_000,
    env: {
      NEXT_PUBLIC_NEXORA_BACKEND: "http://127.0.0.1:8080",
      NEXT_PUBLIC_NEXORA_EMULATOR: "http://127.0.0.1:8090",
    },
  },
});
