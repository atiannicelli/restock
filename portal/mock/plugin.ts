import type { Connect, Plugin } from 'vite';
import { createMockApi } from './api.ts';

/**
 * The Content-Security-Policy the gateway sends with the portal. Library pages under /library/content are kiwix-serve
 * HTML and get no portal policy.
 */
export const PORTAL_CSP = [
  "default-src 'self'",
  "img-src 'self' data: blob:",
  "worker-src 'self' blob:",
  "object-src 'none'",
  "base-uri 'self'",
  "form-action 'self'",
  "frame-ancestors 'none'",
].join('; ');

const csp: Connect.NextHandleFunction = (req, res, next) => {
  if (!req.url?.startsWith('/library/content/')) {
    res.setHeader('Content-Security-Policy', PORTAL_CSP);
    res.setHeader('X-Frame-Options', 'DENY');
  }
  next();
};

/** Serves a mock of the portal API (api/portal.openapi.yaml) from the Vite dev and preview servers. */
export function mockApi(): Plugin {
  const api = createMockApi();
  const handle: Connect.NextHandleFunction = (req, res, next) => api.handle(req, res, next);
  return {
    name: 'restock-mock-api',
    configureServer(server) {
      server.middlewares.use(handle);
    },
    configurePreviewServer(server) {
      server.middlewares.use(csp);
      server.middlewares.use(handle);
    },
  };
}
