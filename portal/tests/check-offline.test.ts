// @vitest-environment node
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { checkOffline, scanText } from '../scripts/check-offline.mjs';

describe('check-offline', () => {
  it('flags absolute and protocol-relative references to other hosts', () => {
    const urls = (text: string) => scanText(text).map((p: { url: string }) => p.url);
    expect(urls('<script src="https://cdn.example.com/x.js"></script>')).toEqual(['https://cdn.example.com/x.js']);
    expect(urls("@font-face{src:url(//fonts.gstatic.com/s/noto.woff2)}")).toEqual(['//fonts.gstatic.com/s/noto.woff2']);
    expect(urls('{"glyphs":"https://tiles.example/{fontstack}/{range}.pbf"}')).toEqual(['https://tiles.example/']);
    expect(urls('new WebSocket("wss://relay.example.net")')).toEqual(['wss://relay.example.net']);
  });

  it('allows namespaces and error text that are never fetched', () => {
    expect(scanText('createElementNS("http://www.w3.org/2000/svg","svg")')).toEqual([]);
    expect(scanText('throw Error("Please report this to https://github.com/markedjs/marked.")')).toEqual([]);
    expect(scanText('a=/^\\/\\//.test(b); c="//"; d="/maps/x"')).toEqual([]);
  });

  it('allows the MapLibre licence comment of any version, and no other GitHub link', () => {
    for (const v of ['6.21.0', '6.22.0', '7.0.1', '8']) {
      expect(scanText(`/* Full text of license: https://github.com/maplibre/maplibre-gl-js/blob/v${v}/LICENSE.txt */`)).toEqual([]);
    }
    expect(scanText('https://github.com/maplibre/maplibre-gl-js/blob/main/src/x.ts')).toHaveLength(1);
  });

  it('checks every text file in a folder', async () => {
    const dir = await mkdtemp(join(tmpdir(), 'offline-'));
    try {
      await mkdir(join(dir, 'assets'));
      await writeFile(join(dir, 'index.html'), '<link rel="stylesheet" href="/assets/a.css">');
      await writeFile(join(dir, 'assets/a.css'), 'body{background:url(https://example.com/bg.png)}');
      await writeFile(join(dir, 'assets/font.woff2'), 'https://ignored.example/');
      await writeFile(join(dir, 'third-party-notices.txt'), 'See https://www.apache.org/licenses/');
      const { files, problems } = await checkOffline(dir);
      expect(files).toBe(2);
      expect(problems).toEqual([expect.objectContaining({ file: 'assets/a.css', url: 'https://example.com/bg.png', line: 1 })]);
    } finally {
      await rm(dir, { recursive: true });
    }
  });
});
