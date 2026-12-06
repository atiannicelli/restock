import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import type { Plugin } from 'vite';

export const NOTICES_FILE = 'third-party-notices.txt';
const source = fileURLToPath(new URL('../../THIRD_PARTY_NOTICES.txt', import.meta.url));

/** Serves the repository's THIRD_PARTY_NOTICES.txt at /third-party-notices.txt in dev and copies it into the build. */
export function thirdPartyNotices(): Plugin {
  return {
    name: 'restock-third-party-notices',
    configureServer(server) {
      server.middlewares.use(`/${NOTICES_FILE}`, (_req, res) => {
        res.setHeader('Content-Type', 'text/plain; charset=utf-8');
        res.end(readFileSync(source));
      });
    },
    generateBundle() {
      this.emitFile({ type: 'asset', fileName: NOTICES_FILE, source: readFileSync(source) });
    },
  };
}
