import preact from '@preact/preset-vite';
import type { ProxyOptions } from 'vite';
import { defineConfig } from 'vitest/config';
import { mockApi } from './mock/plugin.ts';
import { makiIcons } from './plugins/maki.ts';
import { thirdPartyNotices } from './plugins/notices.ts';

// Set RESTOCK_TARGET (for example http://restock.local) to develop against a running restockd instead of the mock.
const target = process.env.RESTOCK_TARGET;
const proxy: Record<string, ProxyOptions> | undefined = target
  ? Object.fromEntries(['/api', '/library/content', '/maps', '/files'].map((p) => [p, { target, changeOrigin: false }]))
  : undefined;

export default defineConfig({
  plugins: [preact(), makiIcons(), thirdPartyNotices(), ...(target ? [] : [mockApi()])],
  server: { proxy, host: true },
  preview: { proxy, host: true },
  build: {
    target: 'es2022',
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    chunkSizeWarningLimit: 1300,
    sourcemap: false,
  },
  worker: { format: 'es' },
  test: {
    environment: 'jsdom',
    include: ['tests/**/*.test.{ts,tsx}'],
    setupFiles: [],
  },
});
