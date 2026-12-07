import { defineConfig, devices } from "@playwright/test";

// The server is started by scripts/run.ts (mise run test:e2e). It sets these.
const baseURL = process.env.E2E_BASE_URL ?? "http://127.0.0.1:8080";
const outputDir = process.env.E2E_OUTPUT_DIR ?? "./.output";

export default defineConfig({
  testDir: "./tests",
  globalSetup: "./global-setup.ts",
  outputDir: `${outputDir}/results`,
  // One server, one database: run the tests one after the other. Each test
  // links its own fake account, so the tests do not depend on each other.
  fullyParallel: false,
  workers: 1,
  retries: 0,
  forbidOnly: !!process.env.CI,
  timeout: 90_000,
  expect: { timeout: 20_000 },
  reporter: [["list"], ["html", { outputFolder: `${outputDir}/report`, open: "never" }]],
  use: {
    baseURL,
    // Fixed locale and time zone: the UI prints times in the browser zone.
    locale: "en-US",
    timezoneId: "UTC",
    acceptDownloads: true,
    storageState: `${outputDir}/auth.json`,
    // Traces, screenshots and videos only for failed tests.
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    video: "retain-on-failure",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
});
