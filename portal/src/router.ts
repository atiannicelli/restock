import { useEffect, useState } from 'preact/hooks';

export interface Route {
  /** The path after `#`, such as `/maps` or `/library/read`. */
  path: string;
  params: URLSearchParams;
}

export function parseHash(hash: string): Route {
  const raw = hash.replace(/^#/, '') || '/';
  const q = raw.indexOf('?');
  const path = (q === -1 ? raw : raw.slice(0, q)) || '/';
  const params = new URLSearchParams(q === -1 ? '' : raw.slice(q + 1));
  return { path: path.startsWith('/') ? path : `/${path}`, params };
}

export type Params = Record<string, string | number | null | undefined | false>;

/** Builds a hash link, such as `#/maps?place=…`, dropping empty values. */
export function href(path: string, params: Params = {}): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null || value === '' || value === false) continue;
    search.set(key, String(value));
  }
  const qs = search.toString();
  return `#${path}${qs ? `?${qs}` : ''}`;
}

const listeners = new Set<() => void>();

function notify() {
  for (const listener of listeners) listener();
}

if (typeof window !== 'undefined') window.addEventListener('hashchange', notify);

export function currentRoute(): Route {
  return parseHash(typeof location === 'undefined' ? '' : location.hash);
}

/** Changes the route. `replace` updates the URL without a new history entry, for state such as map position. */
export function navigate(path: string, params: Params = {}, options: { replace?: boolean } = {}): void {
  const target = href(path, params);
  if (target === location.hash || (target === '#/' && location.hash === '')) return;
  if (options.replace) {
    history.replaceState(history.state, '', target);
    notify();
  } else {
    location.hash = target;
  }
}

export function useRoute(): Route {
  const [route, setRoute] = useState(currentRoute);
  useEffect(() => {
    const update = () => setRoute(currentRoute());
    listeners.add(update);
    update();
    return () => void listeners.delete(update);
  }, []);
  return route;
}

/**
 * Turns a URL from an API response into an in-app link. Portal routes (`/#/…`) become hash links; everything else
 * is returned as-is.
 */
export function appLink(url: string): string {
  if (url.startsWith('/#/')) return url.slice(1);
  return url;
}

/** Library pages open in the reader so the portal's navigation stays on screen. */
export function readerLink(url: string, title?: string): string {
  return href('/library/read', { url, title });
}

export function isLibraryContent(url: string): boolean {
  return url.startsWith('/library/content/');
}
