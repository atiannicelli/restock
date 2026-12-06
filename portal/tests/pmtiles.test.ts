import { VectorTile } from '@mapbox/vector-tile';
import { PbfReader } from 'pbf';
import { PMTiles, TileType, type RangeResponse, type Source } from 'pmtiles';
import { describe, expect, it } from 'vitest';
import { REGION_BBOX, regionLayers } from '../mock/geo';
import { writeArchive } from '../mock/pmtiles';

class BufferSource implements Source {
  constructor(private data: Uint8Array) {}
  getKey() {
    return 'mem';
  }
  async getBytes(offset: number, length: number): Promise<RangeResponse> {
    const slice = this.data.slice(offset, offset + length);
    return { data: slice.buffer };
  }
}

describe('mock PMTiles writer', () => {
  const layers = regionLayers();

  it('writes an archive pmtiles.js can read', async () => {
    const data = writeArchive({ layers: layers.places!, bbox: REGION_BBOX, minZoom: 0, maxZoom: 14, name: 'places', attribution: 'Overture' });
    const archive = new PMTiles(new BufferSource(data));
    const header = await archive.getHeader();
    expect(header.tileType).toBe(TileType.Mvt);
    expect(header.minZoom).toBe(0);
    expect(header.maxZoom).toBe(14);
    expect(header.minLon).toBeCloseTo(REGION_BBOX[0], 4);
    const metadata = (await archive.getMetadata()) as { vector_layers: { id: string }[] };
    expect(metadata.vector_layers.map((l) => l.id)).toEqual(['place']);

    // Burlington's city centre at z14.
    const n = 2 ** 14;
    const x = Math.floor(((-73.2121 + 180) / 360) * n);
    const lat = (44.4759 * Math.PI) / 180;
    const y = Math.floor(((1 - Math.log(Math.tan(lat) + 1 / Math.cos(lat)) / Math.PI) / 2) * n);
    const tile = await archive.getZxy(14, x, y);
    expect(tile).toBeDefined();
    const vt = new VectorTile(new PbfReader(new Uint8Array(tile!.data)));
    const place = vt.layers.place!;
    expect(place.length).toBeGreaterThan(0);
    const names = Array.from({ length: place.length }, (_, i) => place.feature(i).properties['@name']);
    expect(names).toContain('Church Street Pharmacy');
  });

  it('skips tiles outside the data', async () => {
    const data = writeArchive({ layers: layers.places!, bbox: REGION_BBOX, minZoom: 0, maxZoom: 14, name: 'places', attribution: 'Overture' });
    const archive = new PMTiles(new BufferSource(data));
    expect(await archive.getZxy(14, 0, 0)).toBeUndefined();
  });
});
