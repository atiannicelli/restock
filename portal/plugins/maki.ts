import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, join } from 'node:path';
import type { Plugin } from 'vite';

const VIRTUAL_ID = 'virtual:maki-icons';
const RESOLVED_ID = `\0${VIRTUAL_ID}`;

export const MAKI_ICONS = [
  'hospital',
  'doctor',
  'pharmacy',
  'shelter',
  'police',
  'fire-station',
  'drinking-water',
  'restaurant',
  'grocery',
  'fuel',
  'hardware',
  'lodging',
  'town-hall',
  'marker',
] as const;

function decodeEntities(value: string): string {
  return value
    .replace(/&#x([0-9a-f]+);/gi, (_, hex: string) => String.fromCodePoint(parseInt(hex, 16)))
    .replace(/&#(\d+);/g, (_, dec: string) => String.fromCodePoint(Number(dec)))
    .replace(/\s+/g, ' ')
    .trim();
}

/** Reads the path data of each Maki icon (CC0) the portal uses and exports it as `{ name: d }`. */
export function readMakiPaths(names: readonly string[] = MAKI_ICONS): Record<string, string> {
  const require = createRequire(import.meta.url);
  const root = join(dirname(require.resolve('@mapbox/maki/package.json')), 'icons');
  const out: Record<string, string> = {};
  for (const name of names) {
    const svg = readFileSync(join(root, `${name}.svg`), 'utf8');
    const paths = [...svg.matchAll(/<path[^>]*\sd="([^"]+)"/g)].map((m) => decodeEntities(m[1]!));
    if (!paths.length) throw new Error(`Maki icon ${name} has no path`);
    out[name] = paths.join(' ');
  }
  return out;
}

export function makiIcons(): Plugin {
  return {
    name: 'resupply:maki-icons',
    resolveId(id) {
      return id === VIRTUAL_ID ? RESOLVED_ID : null;
    },
    load(id) {
      if (id !== RESOLVED_ID) return null;
      return `export default ${JSON.stringify(readMakiPaths())};`;
    },
  };
}
