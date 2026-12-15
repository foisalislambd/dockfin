import { defineConfig, devices } from '@playwright/test'

// The e2e suite registers the first admin and creates/deploys/deletes real
// resources. Refuse to run it against anything but a local instance.
const baseURL = process.env.PLAYWRIGHT_BASE_URL || 'http://127.0.0.1:8000'
const host = new URL(baseURL).hostname
if (!['127.0.0.1', 'localhost', '::1'].includes(host) && process.env.PLAYWRIGHT_ALLOW_REMOTE !== '1') {
  throw new Error(
    `Refusing to run destructive e2e tests against ${baseURL}. Set PLAYWRIGHT_ALLOW_REMOTE=1 only for a throwaway instance.`,
  )
}

export default defineConfig({
  testDir: './e2e',
  timeout: 180_000,
  expect: { timeout: 15_000 },
  fullyParallel: false,
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  use: {
    baseURL,
    trace: 'retain-on-failure',
  },
  projects: [
    { name: 'desktop', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } } },
    { name: 'mobile', use: { ...devices['Pixel 5'] } },
  ],
})
