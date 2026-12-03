import { defineConfig, devices } from "playwright/test";

// The backend allows only http://localhost:3000 as an origin by default, so the
// dev server and baseURL must use that exact host (not 127.0.0.1).
const APP_URL = "http://localhost:3000";

export default defineConfig({
  testDir: "e2e",
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["github"], ["list"]] : "list",
  use: {
    baseURL: APP_URL,
    trace: "on-first-retry",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: {
    command: "npm run dev",
    url: APP_URL,
    reuseExistingServer: !process.env.CI,
    timeout: 120_000,
    env: {
      NEXT_PUBLIC_NEXORA_BACKEND: "http://127.0.0.1:8080",
      NEXT_PUBLIC_NEXORA_EMULATOR: "http://127.0.0.1:8090",
    },
  },
});
