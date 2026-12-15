import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  plugins: [react()],
  test: {
    environment: 'jsdom',
    setupFiles: './src/test/setup.ts',
    include: ['src/**/*.vitest.ts', 'src/**/*.vitest.tsx'],
    // Slow CI / shared runners: the 5s default flakes on user-event typing tests.
    testTimeout: 20_000,
  },
})
