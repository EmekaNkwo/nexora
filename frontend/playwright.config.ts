import { defineConfig, devices } from "playwright/test";

// The backend allows only http://localhost:3000 as an origin by default, so the
// app server (production build, which was far less flaky than `next dev` under test) and baseURL must use that exact host (not 127.0.0.1).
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
    command: "npm run build && npm run start",
    url: APP_URL,
    reuseExistingServer: !process.env.CI,
    timeout: 180_000,
    env: {
      NEXT_PUBLIC_NEXORA_BACKEND: "http://127.0.0.1:8080",
      NEXT_PUBLIC_NEXORA_EMULATOR: "http://127.0.0.1:8090",
    },
  },
});
