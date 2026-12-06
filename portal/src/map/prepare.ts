import type { FontFacesSpecification, StyleSpecification } from '@maplibre/maplibre-gl-style-spec';
import { mapFontFaces } from '../fonts';
import { textFonts } from './style';

/**
 * Points stockpile URLs in a style at the origin the portal was opened from. Styles carry absolute URLs built from
 * the request's host, and a phone that opened the portal by IP address may not resolve `restock.local`.
 */
export function rebaseUrl(raw: string, origin: string): string {
  const prefix = raw.startsWith('pmtiles://') ? 'pmtiles://' : '';
  const rest = raw.slice(prefix.length);
  try {
    const url = new URL(rest, origin);
    if (!url.pathname.startsWith('/maps/')) return raw;
    // Keep the path as written: URL would percent-encode `{fontstack}` and `{z}` templates.
    return `${prefix}${origin}${rest.replace(/^[a-z][a-z0-9+.-]*:\/\/[^/]*/i, '')}`;
  } catch {
    return raw;
  }
}

/** Prepares a style document for this device: local URLs, and bundled fonts when the style has no glyphs. */
export function prepareStyle(style: StyleSpecification, origin: string = location.origin): StyleSpecification {
  const sources: StyleSpecification['sources'] = {};
  for (const [id, source] of Object.entries(style.sources)) {
    const next = { ...source } as typeof source & { url?: string; tiles?: string[] };
    if (typeof next.url === 'string') next.url = rebaseUrl(next.url, origin);
    if (Array.isArray(next.tiles)) next.tiles = next.tiles.map((t) => rebaseUrl(t, origin));
    sources[id] = next;
  }
  const out: StyleSpecification = { ...style, sources };
  if (typeof style.glyphs === 'string') out.glyphs = rebaseUrl(style.glyphs, origin);
  if (typeof style.sprite === 'string') out.sprite = rebaseUrl(style.sprite, origin);
  if (!style.glyphs && !style['font-faces']) {
    out['font-faces'] = mapFontFaces(textFonts(style)) as FontFacesSpecification;
  }
  return out;
}
