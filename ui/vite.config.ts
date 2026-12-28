// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import tailwindcss from '@tailwindcss/vite';
import react from '@vitejs/plugin-react';
import type { Plugin } from 'vite';
import { defineConfig } from 'vitest/config';

// The meshi API the dev server proxies to; `make dev` serves it on :8080.
// The Host header stays the browser's (localhost:5173): for sign-in
// sessions through Vite, start the dev server with
// --public-url http://localhost:5173.
const apiTarget = process.env.MESHI_API ?? 'http://localhost:8080';

const outDir = resolve(import.meta.dirname, 'dist');

// keepGitkeep re-creates dist/.gitkeep after a build emptied dist: the Go
// side embeds dist (ui/embed.go) and needs the directory in a checkout
// that has no build.
function keepGitkeep(): Plugin {
  return {
    name: 'meshi-keep-gitkeep',
    apply: 'build',
    closeBundle() {
      mkdirSync(outDir, { recursive: true });
      writeFileSync(resolve(outDir, '.gitkeep'), '');
    },
  };
}

export default defineConfig({
  plugins: [react(), tailwindcss(), keepGitkeep()],
  server: {
    port: 5173,
    proxy: {
      // ws: the terminals on hosts.
      '/api': { target: apiTarget, ws: true },
      // Sign-in with identity providers: /auth/login/<id> and the callbacks.
      '/auth/': { target: apiTarget },
      '/healthz': { target: apiTarget },
    },
  },
  build: {
    outDir,
    emptyOutDir: true,
    sourcemap: false,
    chunkSizeWarningLimit: 600,
    rollupOptions: {
      output: {
        // Libraries change less often than the app: their own file stays cached.
        manualChunks(id) {
          if (!id.includes('/node_modules/')) return undefined;
          if (/\/node_modules\/(react|react-dom|scheduler|react-router)\//.test(id)) return 'react';
          if (id.includes('/node_modules/@tanstack/')) return 'tanstack';
          // Only the terminal's page loads it.
          if (id.includes('/node_modules/@xterm/')) return 'xterm';
          return 'vendor';
        },
      },
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test/setup.ts'],
    include: ['src/**/*.test.{ts,tsx}'],
    css: false,
    restoreMocks: true,
    // Ample: a test that ran out of time goes on beside the next one, and
    // fails that too.
    testTimeout: 60_000,
  },
});
