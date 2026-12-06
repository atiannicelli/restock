import GeoJSONVT from 'geojson-vt';
import { zxyToTileId } from 'pmtiles';
import vtpbf from 'vt-pbf';
import type { FeatureCollection } from 'geojson';

/**
 * Writes a small, uncompressed PMTiles v3 archive from GeoJSON so the mock serves real vector tiles over HTTP Range
 * requests, exactly as the gateway serves Overture extracts.
 */

export interface ArchiveInput {
  layers: Record<string, FeatureCollection>;
  bbox: [number, number, number, number];
  minZoom: number;
  maxZoom: number;
  name: string;
  attribution: string;
}

function writeVarint(out: number[], value: number): void {
  let v = value;
  while (v >= 0x80) {
    out.push((v % 0x80) | 0x80);
    v = Math.floor(v / 0x80);
  }
  out.push(v);
}

interface Entry {
  tileId: number;
  offset: number;
  length: number;
}

function serializeDirectory(entries: Entry[]): Uint8Array {
  const out: number[] = [];
  writeVarint(out, entries.length);
  let last = 0;
  for (const e of entries) {
    writeVarint(out, e.tileId - last);
    last = e.tileId;
  }
  for (const _ of entries) writeVarint(out, 1);
  for (const e of entries) writeVarint(out, e.length);
  entries.forEach((e, i) => {
    const prev = entries[i - 1];
    writeVarint(out, prev && e.offset === prev.offset + prev.length ? 0 : e.offset + 1);
  });
  return Uint8Array.from(out);
}

function lon2tile(lon: number, z: number): number {
  return Math.floor(((lon + 180) / 360) * 2 ** z);
}

function lat2tile(lat: number, z: number): number {
  const r = (lat * Math.PI) / 180;
  return Math.floor(((1 - Math.log(Math.tan(r) + 1 / Math.cos(r)) / Math.PI) / 2) * 2 ** z);
}

export function writeArchive(input: ArchiveInput): Uint8Array {
  const indexes = Object.entries(input.layers).map(
    ([name, data]) =>
      [name, new GeoJSONVT(data, { maxZoom: input.maxZoom, indexMaxZoom: input.maxZoom, indexMaxPoints: 0, buffer: 64, extent: 4096 })] as const,
  );
  const tiles: { tileId: number; data: Uint8Array }[] = [];
  const [west, south, east, north] = input.bbox;
  for (let z = input.minZoom; z <= input.maxZoom; z++) {
    const max = 2 ** z - 1;
    const x0 = Math.max(0, lon2tile(west, z));
    const x1 = Math.min(max, lon2tile(east, z));
    const y0 = Math.max(0, lat2tile(north, z));
    const y1 = Math.min(max, lat2tile(south, z));
    for (let x = x0; x <= x1; x++) {
      for (let y = y0; y <= y1; y++) {
        const layers: Record<string, unknown> = {};
        for (const [name, index] of indexes) {
          const tile = index.getTile(z, x, y);
          if (tile && tile.features.length) layers[name] = tile;
        }
        if (!Object.keys(layers).length) continue;
        tiles.push({ tileId: zxyToTileId(z, x, y), data: vtpbf.fromGeojsonVt(layers as never, { version: 2 }) });
      }
    }
  }
  tiles.sort((a, b) => a.tileId - b.tileId);

  const entries: Entry[] = [];
  let offset = 0;
  for (const t of tiles) {
    entries.push({ tileId: t.tileId, offset, length: t.data.length });
    offset += t.data.length;
  }
  const directory = serializeDirectory(entries);
  const metadata = new TextEncoder().encode(
    JSON.stringify({
      name: input.name,
      attribution: input.attribution,
      vector_layers: Object.keys(input.layers).map((id) => ({ id, fields: {}, minzoom: input.minZoom, maxzoom: input.maxZoom })),
    }),
  );

  const HEADER = 127;
  const total = HEADER + directory.length + metadata.length + offset;
  const buf = new Uint8Array(total);
  const view = new DataView(buf.buffer);
  buf.set(new TextEncoder().encode('PMTiles'), 0);
  view.setUint8(7, 3);
  const u64 = (at: number, value: number) => view.setBigUint64(at, BigInt(value), true);
  const rootOffset = HEADER;
  const metaOffset = rootOffset + directory.length;
  const dataOffset = metaOffset + metadata.length;
  u64(8, rootOffset);
  u64(16, directory.length);
  u64(24, metaOffset);
  u64(32, metadata.length);
  u64(40, dataOffset);
  u64(48, 0);
  u64(56, dataOffset);
  u64(64, offset);
  u64(72, entries.length);
  u64(80, entries.length);
  u64(88, entries.length);
  view.setUint8(96, 1);
  view.setUint8(97, 1);
  view.setUint8(98, 1);
  view.setUint8(99, 1);
  view.setUint8(100, input.minZoom);
  view.setUint8(101, input.maxZoom);
  const e7 = (v: number) => Math.round(v * 1e7);
  view.setInt32(102, e7(west), true);
  view.setInt32(106, e7(south), true);
  view.setInt32(110, e7(east), true);
  view.setInt32(114, e7(north), true);
  view.setUint8(118, Math.min(input.maxZoom, Math.max(input.minZoom, 12)));
  view.setInt32(119, e7((west + east) / 2), true);
  view.setInt32(123, e7((south + north) / 2), true);
  buf.set(directory, rootOffset);
  buf.set(metadata, metaOffset);
  let at = dataOffset;
  for (const t of tiles) {
    buf.set(t.data, at);
    at += t.data.length;
  }
  return buf;
}
