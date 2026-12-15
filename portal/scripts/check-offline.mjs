#!/usr/bin/env node
// Fails the build if the portal bundle refers to anything off the Snug Harbor Mac. The portal has to work with no
// internet, so every script, style, font, image, glyph and tile must come from the same origin. A small allowlist
// covers URLs that are never fetched: XML namespaces, links in library error messages and licence comments.
// SKIPPED files are documents for people to read, not resources the portal loads.

import { readdir, readFile } from 'node:fs/promises';
import { extname, join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';

// The licence comment MapLibre puts in its worker names the version it is, so any version is allowed.
export const LICENCE_COMMENT = /^https:\/\/github\.com\/maplibre\/maplibre-gl-js\/blob\/v\d+(\.\d+)*\/LICENSE\.txt$/;

export const ALLOWED = new Map([
  ['http://www.w3.org/2000/svg', 'SVG namespace'],
  ['http://www.w3.org/1999/xhtml', 'XHTML namespace'],
  ['http://www.w3.org/1999/xlink', 'XLink namespace'],
  ['http://www.w3.org/1998/Math/MathML', 'MathML namespace'],
  ['http://www.w3.org/XML/1998/namespace', 'XML namespace'],
  ['https://maplibre.org/', 'link in MapLibre attribution and logo controls, which the portal does not add'],
  ['https://maplibre.invalid/', 'base URL MapLibre uses to parse link protocols'],
  ['https://github.com/mapbox/mapbox-gl-js/issues/2907', 'MapLibre warning text'],
  ['https://wiki.openstreetmap.org/wiki/This_map_requires_WebGL', 'MapLibre WebGL error text'],
  ['https://github.com/protomaps/PMTiles/tree/main/js', 'PMTiles error text'],
  ['https://github.com/markedjs/marked', 'marked error text'],
]);

export const SKIPPED = new Map([['third-party-notices.txt', 'licence texts of the bundled software, read by people']]);

const TEXT = new Set(['.html', '.htm', '.js', '.mjs', '.cjs', '.css', '.json', '.svg', '.webmanifest', '.txt', '.xml', '.map']);

// Absolute URLs with a host, and protocol-relative URLs in a quoted string, attribute or CSS url().
const ABSOLUTE = /\b(?:https?|wss?|ftp):\/\/[^\s"'`<>()\\,;{}]+/gi;
const RELATIVE = /(?<=["'`(=]\s*)\/\/[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}(?=[/:"'`)?#])[^\s"'`<>()\\]*/gi;

function trimUrl(url) {
  return url.replace(/[.\]]+$/, '');
}

export function scanText(text) {
  const found = [];
  for (const re of [ABSOLUTE, RELATIVE]) {
    for (const match of text.matchAll(re)) {
      const url = trimUrl(match[0]);
      if (ALLOWED.has(url) || LICENCE_COMMENT.test(url)) continue;
      const line = text.slice(0, match.index).split('\n').length;
      const start = Math.max(0, match.index - 40);
      found.push({ url, line, context: text.slice(start, match.index + match[0].length + 20).replace(/\s+/g, ' ') });
    }
  }
  return found;
}

async function* walk(dir) {
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) yield* walk(path);
    else yield path;
  }
}

export async function checkOffline(dir) {
  const problems = [];
  let files = 0;
  for await (const path of walk(dir)) {
    if (!TEXT.has(extname(path).toLowerCase()) || SKIPPED.has(relative(dir, path))) continue;
    files += 1;
    for (const hit of scanText(await readFile(path, 'utf8'))) problems.push({ file: relative(dir, path), ...hit });
  }
  return { files, problems };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const dir = process.argv[2] ?? 'dist';
  const { files, problems } = await checkOffline(dir);
  if (!files) {
    console.error(`check-offline: no files to check in ${dir}`);
    process.exit(1);
  }
  if (problems.length) {
    console.error(`check-offline: ${problems.length} reference(s) to other hosts in ${dir}:`);
    for (const p of problems) console.error(`  ${p.file}:${p.line}  ${p.url}\n      …${p.context}…`);
    console.error('The portal must work with no internet. Bundle the asset, or add a never-fetched URL to ALLOWED.');
    process.exit(1);
  }
  console.log(`check-offline: ${files} files in ${dir} refer to no other hosts.`);
}
