import { validateStyleMin, type StyleSpecification } from '@maplibre/maplibre-gl-style-spec';
import { describe, expect, it } from 'vitest';
import type { MapSource } from '../src/api/types';
import { mapCredits } from '../src/map/credit';
import { placeGroupExpression } from '../src/map/groups';
import { readParams } from '../src/map/params';
import { prepareStyle, rebaseUrl } from '../src/map/prepare';
import { buildStyle, overlayFont, textFonts } from '../src/map/style';

function source(kind: 'overview' | 'region', themes: string[]): MapSource {
  return {
    stock_id: 'stk_1',
    item_id: `overture-${kind}`,
    kind,
    name: kind === 'overview' ? 'World' : 'Vermont',
    bbox: kind === 'overview' ? [-180, -85, 180, 85] : [-73.4, 42.7, -71.5, 45],
    min_zoom: 0,
    max_zoom: kind === 'overview' ? 7 : 14,
    release: '2026-11-18.0',
    themes,
    files: themes.map((theme) => ({ theme, url: `/maps/data/stk_1/${kind}-${theme}.pmtiles`, bytes: 1 })),
    state: 'ready',
    last_restocked_at: null,
  } as MapSource;
}

const ALL = ['base', 'buildings', 'transportation', 'divisions', 'addresses', 'places'];

describe('buildStyle', () => {
  it.each(['light', 'dark'] as const)('builds a valid %s style from every theme', (theme) => {
    const style = buildStyle({ overview: source('overview', ALL), regions: [source('region', ALL)], theme });
    expect(validateStyleMin(style)).toEqual([]);
    expect(Object.values(style.sources).map((s) => (s as { url: string }).url)).toContain(
      'pmtiles:///maps/data/stk_1/region-places.pmtiles',
    );
    expect(style.glyphs).toBeUndefined();
    expect(textFonts(style).size).toBeGreaterThan(0);
  });

  it('leaves out sources that are offline', () => {
    const offline = { ...source('region', ALL), state: 'offline' } as MapSource;
    const style = buildStyle({ overview: source('overview', ['base']), regions: [offline], theme: 'light' });
    expect(Object.keys(style.sources)).toEqual(['overview-0-base']);
  });

  it('has a valid place group expression', () => {
    const style: StyleSpecification = {
      version: 8,
      sources: { p: { type: 'vector', tiles: ['/t/{z}/{x}/{y}.pbf'] } },
      layers: [{ id: 'p', type: 'circle', source: 'p', 'source-layer': 'place', filter: ['==', placeGroupExpression(), 'hospital'] }],
    };
    expect(validateStyleMin(style)).toEqual([]);
  });
});

describe('prepareStyle', () => {
  const origin = 'http://192.168.1.20';

  it('points stockpile URLs at the page origin and leaves others alone', () => {
    expect(rebaseUrl('pmtiles://http://restock.local/maps/data/a/base.pmtiles', origin)).toBe(
      'pmtiles://http://192.168.1.20/maps/data/a/base.pmtiles',
    );
    expect(rebaseUrl('/maps/glyphs/{fontstack}/{range}.pbf', origin)).toBe('http://192.168.1.20/maps/glyphs/{fontstack}/{range}.pbf');
    expect(rebaseUrl('http://restock.local/library/x', origin)).toBe('http://restock.local/library/x');
  });

  it('adds bundled font faces when the style has no glyphs', () => {
    const style = buildStyle({ overview: null, regions: [source('region', ALL)], theme: 'light', resolveUrl: (u) => `http://restock.local${u}` });
    const prepared = prepareStyle(style, origin);
    expect((prepared.sources['region-0-places'] as { url: string }).url).toBe(
      'pmtiles://http://192.168.1.20/maps/data/stk_1/region-places.pmtiles',
    );
    const faces = prepared['font-faces'] as Record<string, { url: string }[]>;
    expect(Object.keys(faces).sort()).toEqual([...textFonts(style)].sort());
    for (const list of Object.values(faces)) {
      expect(list.length).toBeGreaterThan(0);
      for (const face of list) expect(face.url).toMatch(/\.woff2$/);
    }
    expect(validateStyleMin(prepared)).toEqual([]);
  });

  it('keeps glyphs when the style has them', () => {
    const prepared = prepareStyle({ version: 8, glyphs: 'http://restock.local/maps/glyphs/{fontstack}/{range}.pbf', sources: {}, layers: [] }, origin);
    expect(prepared.glyphs).toBe('http://192.168.1.20/maps/glyphs/{fontstack}/{range}.pbf');
    expect(prepared['font-faces']).toBeUndefined();
  });
});

describe('readParams', () => {
  it('reads valid map links and ignores bad values', () => {
    const p = readParams(new URLSearchParams('lat=44.47&lon=-73.21&zoom=15&group=hospital&bbox=-73.3,44.4,-73.1,44.6&q=%20water%20'));
    expect(p).toMatchObject({ lat: 44.47, lon: -73.21, zoom: 15, group: 'hospital', bbox: [-73.3, 44.4, -73.1, 44.6], q: 'water' });
    const bad = readParams(new URLSearchParams('lat=95&lon=10&group=pizza&bbox=1,2,3&zoom=x'));
    expect(bad).toMatchObject({ lat: null, lon: null, group: null, bbox: null, zoom: null });
  });
});

describe('overlayFont', () => {
  const symbol = (id: string, font: unknown) =>
    ({ id, type: 'symbol', source: 's', layout: { 'text-field': 'x', 'text-font': font } }) as StyleSpecification['layers'][number];

  it('uses the bold face of a portal-built style', () => {
    const style = buildStyle({ overview: source('overview', ALL), regions: [], theme: 'light' });
    expect(overlayFont(style)).toEqual(['Noto Sans Bold']);
  });

  it('falls back to the medium face when the style has no bold', () => {
    const layers = [
      symbol('a', ['Noto Sans Regular']),
      symbol('b', ['match', ['get', 'k'], 'x', ['literal', ['Noto Sans Medium']], ['literal', ['Noto Sans Italic']]]),
    ];
    expect(overlayFont({ layers })).toEqual(['Noto Sans Medium']);
    expect(overlayFont({ layers: [symbol('a', ['Noto Sans Italic']), symbol('b', ['Noto Sans Regular'])] })).toEqual([
      'Noto Sans Regular',
    ]);
  });
});

describe('mapCredits', () => {
  it('names OpenStreetMap and Overture whenever a stocked map credits them', () => {
    expect(
      mapCredits([
        '© OpenStreetMap contributors, Overture Maps Foundation',
        'Overture Maps Foundation, © OpenStreetMap contributors, and the sources listed at docs.overturemaps.org/attribution',
      ]),
    ).toEqual(['© OpenStreetMap contributors', '© Overture Maps Foundation']);
  });

  it('keeps other credits as they are', () => {
    expect(mapCredits(['Overture Maps Foundation', 'Terrain © Mapterhorn'])).toEqual([
      '© Overture Maps Foundation',
      'Terrain © Mapterhorn',
    ]);
  });
});
