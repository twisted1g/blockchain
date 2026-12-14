import { defineConfig, devices } from '@playwright/test'

export default defineConfig({
  testDir: './e2e',
  testMatch: process.env.BC_LIVE === '1' ? '**/*.live.spec.ts' : '**/*.spec.ts',
  testIgnore: process.env.BC_LIVE === '1' ? [] : ['**/*.live.spec.ts'],
  timeout: 90000,
  expect: { timeout: 10000 },
  fullyParallel: false,
  workers: 1,
  reporter: 'list',
  use: {
    baseURL: process.env.BC_WEB_URL || 'http://127.0.0.1:5174',
    trace: 'retain-on-failure',
  },
  webServer: process.env.BC_WEB_URL
    ? undefined
    : {
        command: 'npm run dev -- --port 5174 --strictPort --bypass-lock',
        url: 'http://127.0.0.1:5174',
        reuseExistingServer: false,
        env: { BC_BROWSER_TEST: '1' },
      },
  projects: [
    {
      name: 'chromium',
      use: {
        ...devices['Desktop Chrome'],
        channel: process.env.BC_CHROME_CHANNEL || 'chromium',
      },
    },
    { name: 'firefox', use: { ...devices['Desktop Firefox'] } },
    { name: 'webkit', use: { ...devices['Desktop Safari'] } },
  ],
})
