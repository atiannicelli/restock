import type {
  ExpressionSpecification,
  FilterSpecification,
  LayerSpecification,
  SourceSpecification,
  StyleSpecification,
} from '@maplibre/maplibre-gl-style-spec';
import type { MapSource, OvertureTheme } from '../api/types';
import { GROUP_ORDER, GROUPS, placeGroupExpression } from './groups.ts';

export type Palette = typeof LIGHT;
export type ThemeName = 'light' | 'dark';

export const LIGHT = {
  background: '#f3f0e8',
  water: '#a9cde6',
  waterLine: '#86b6d8',
  waterText: '#2f5f84',
  forest: '#cfe2c0',
  grass: '#dde9cb',
  crop: '#ece8d0',
  wetland: '#d2e5dc',
  barren: '#ebe5d8',
  snow: '#f8fbfd',
  urban: '#e9e5de',
  park: '#cfe5bf',
  medical: '#f5dcdc',
  education: '#efe6cc',
  cemetery: '#d8e3d2',
  industrial: '#e6e1e8',
  building: '#ddd5ca',
  buildingLine: '#c9bfb2',
  motorway: '#f0ad5e',
  motorwayCasing: '#c9853a',
  trunk: '#f5c582',
  primary: '#fbe1a0',
  secondary: '#fff2c4',
  minor: '#ffffff',
  casing: '#cbc3b6',
  path: '#a99d89',
  rail: '#9d968f',
  boundaryCountry: '#7d6b98',
  boundaryRegion: '#a796bd',
  text: '#262626',
  textMuted: '#5a5a5a',
  halo: '#ffffff',
  address: '#7a6f62',
  placeDot: '#7b6f8f',
};

export const DARK: Palette = {
  background: '#1b2026',
  water: '#0f2b40',
  waterLine: '#1d4361',
  waterText: '#8bb7d8',
  forest: '#1f3125',
  grass: '#243326',
  crop: '#2a2c22',
  wetland: '#1f3130',
  barren: '#2a2925',
  snow: '#33393f',
  urban: '#23272d',
  park: '#1f3423',
  medical: '#3a2427',
  education: '#332f22',
  cemetery: '#25302a',
  industrial: '#2b2832',
  building: '#2d333b',
  buildingLine: '#3a424c',
  motorway: '#a5743a',
  motorwayCasing: '#6b4a24',
  trunk: '#8c6a3d',
  primary: '#6d5b3c',
  secondary: '#55503f',
  minor: '#3d454f',
  casing: '#14181d',
  path: '#7a7468',
  rail: '#6d6a66',
  boundaryCountry: '#a998c4',
  boundaryRegion: '#6f6488',
  text: '#ececec',
  textMuted: '#b8b8b8',
  halo: '#1b2026',
  address: '#a59a8c',
  placeDot: '#a596bd',
};

export const FONT_REGULAR = ['Noto Sans Regular'];
export const FONT_BOLD = ['Noto Sans Bold'];
export const FONT_ITALIC = ['Noto Sans Italic'];

const NAME: ExpressionSpecification = ['coalesce', ['get', '@name'], ['get', 'name'], ''];

interface StyleSource {
  id: string;
  kind: MapSource['kind'];
  theme: OvertureTheme;
  maxZoom: number;
}

type LayerTemplate = (source: StyleSource, palette: Palette) => LayerSpecification | LayerSpecification[] | null;

interface ThemeLayers {
  theme: OvertureTheme;
  layers: LayerTemplate[];
}

function lerp(stops: [number, number][]): ExpressionSpecification {
  return ['interpolate', ['exponential', 1.6], ['zoom'], ...stops.flat()] as ExpressionSpecification;
}

const ROAD_CLASSES = {
  motorway: ['motorway'],
  trunk: ['trunk'],
  primary: ['primary'],
  secondary: ['secondary'],
  tertiary: ['tertiary'],
  minor: ['residential', 'living_street', 'unclassified', 'service', 'unknown'],
  path: ['pedestrian', 'footway', 'steps', 'path', 'track', 'cycleway', 'bridleway', 'sidewalk', 'crosswalk'],
} as const;

function classIn(classes: readonly string[]): ExpressionSpecification {
  return ['in', ['get', 'class'], ['literal', classes]] as ExpressionSpecification;
}

function roadLayers(
  id: string,
  classes: readonly string[],
  minzoom: number,
  widths: [number, number][],
  color: (p: Palette) => string,
  casing: (p: Palette) => string | null,
): LayerTemplate {
  return (s, p) => {
    const filter: FilterSpecification = ['all', ['==', ['get', 'subtype'], 'road'], classIn(classes)];
    const layers: LayerSpecification[] = [];
    const casingColor = casing(p);
    if (casingColor) {
      layers.push({
        id: `${s.id}-${id}-casing`,
        type: 'line',
        source: s.id,
        'source-layer': 'segment',
        minzoom: Math.max(minzoom, 10),
        filter,
        layout: { 'line-cap': 'round', 'line-join': 'round' },
        paint: { 'line-color': casingColor, 'line-width': lerp(widths.map(([z, w]) => [z, w + 2])) },
      });
    }
    layers.push({
      id: `${s.id}-${id}`,
      type: 'line',
      source: s.id,
      'source-layer': 'segment',
      minzoom,
      filter,
      layout: { 'line-cap': 'round', 'line-join': 'round' },
      paint: { 'line-color': color(p), 'line-width': lerp(widths) },
    });
    return layers;
  };
}

const BASE: ThemeLayers = {
  theme: 'base',
  layers: [
    (s, p) => ({
      id: `${s.id}-land-cover`,
      type: 'fill',
      source: s.id,
      'source-layer': 'land_cover',
      paint: {
        'fill-color': [
          'match',
          ['get', 'subtype'],
          'forest', p.forest,
          ['grass', 'shrub'], p.grass,
          'crop', p.crop,
          ['wetland', 'mangrove', 'moss'], p.wetland,
          'barren', p.barren,
          'snow', p.snow,
          'urban', p.urban,
          p.background,
        ],
        'fill-opacity': ['interpolate', ['linear'], ['zoom'], 0, 0.9, 12, 0.6],
      },
    }),
    (s, p) => ({
      id: `${s.id}-land`,
      type: 'fill',
      source: s.id,
      'source-layer': 'land',
      filter: ['match', ['get', 'subtype'], ['forest', 'grass', 'shrub', 'wetland', 'sand', 'rock', 'glacier'], true, false],
      paint: {
        'fill-color': [
          'match',
          ['get', 'subtype'],
          'forest', p.forest,
          ['grass', 'shrub'], p.grass,
          'wetland', p.wetland,
          'glacier', p.snow,
          p.barren,
        ],
        'fill-opacity': 0.7,
      },
    }),
    (s, p) => ({
      id: `${s.id}-land-use`,
      type: 'fill',
      source: s.id,
      'source-layer': 'land_use',
      minzoom: 9,
      filter: [
        'match',
        ['get', 'subtype'],
        ['park', 'recreation', 'protected', 'medical', 'education', 'cemetery', 'industrial', 'golf', 'campground'],
        true,
        false,
      ],
      paint: {
        'fill-color': [
          'match',
          ['get', 'subtype'],
          ['park', 'recreation', 'protected', 'golf', 'campground'], p.park,
          'medical', p.medical,
          'education', p.education,
          'cemetery', p.cemetery,
          'industrial', p.industrial,
          p.urban,
        ],
        'fill-opacity': 0.8,
      },
    }),
    (s, p) => ({
      id: `${s.id}-water`,
      type: 'fill',
      source: s.id,
      'source-layer': 'water',
      filter: ['==', ['geometry-type'], 'Polygon'],
      paint: { 'fill-color': p.water },
    }),
    (s, p) => ({
      id: `${s.id}-waterway`,
      type: 'line',
      source: s.id,
      'source-layer': 'water',
      minzoom: 8,
      filter: ['==', ['geometry-type'], 'LineString'],
      layout: { 'line-cap': 'round', 'line-join': 'round' },
      paint: {
        'line-color': p.waterLine,
        'line-width': lerp([
          [8, 0.5],
          [14, 2],
          [18, 6],
        ]),
        'line-dasharray': ['case', ['==', ['get', 'is_intermittent'], true], ['literal', [2, 2]], ['literal', [1, 0]]],
      },
    }),
  ],
};

const BUILDINGS: ThemeLayers = {
  theme: 'buildings',
  layers: [
    (s, p) => ({
      id: `${s.id}-building`,
      type: 'fill',
      source: s.id,
      'source-layer': 'building',
      minzoom: 14,
      paint: {
        'fill-color': p.building,
        'fill-outline-color': p.buildingLine,
        'fill-opacity': ['interpolate', ['linear'], ['zoom'], 14, 0.4, 16, 1],
      },
    }),
  ],
};

const TRANSPORTATION: ThemeLayers = {
  theme: 'transportation',
  layers: [
    (s, p) => ({
      id: `${s.id}-path`,
      type: 'line',
      source: s.id,
      'source-layer': 'segment',
      minzoom: 14,
      filter: ['all', ['==', ['get', 'subtype'], 'road'], classIn(ROAD_CLASSES.path)],
      layout: { 'line-join': 'round' },
      paint: {
        'line-color': p.path,
        'line-width': lerp([
          [14, 0.6],
          [18, 2],
        ]),
        'line-dasharray': ['literal', [2, 1.5]],
      },
    }),
    (s, p) => ({
      id: `${s.id}-rail`,
      type: 'line',
      source: s.id,
      'source-layer': 'segment',
      minzoom: 8,
      filter: ['==', ['get', 'subtype'], 'rail'],
      paint: {
        'line-color': p.rail,
        'line-width': lerp([
          [8, 0.5],
          [16, 2],
        ]),
      },
    }),
    roadLayers('minor', ROAD_CLASSES.minor, 12, [[12, 0.5], [14, 2], [18, 14]], (p) => p.minor, (p) => p.casing),
    roadLayers('tertiary', ROAD_CLASSES.tertiary, 9, [[9, 0.5], [13, 2], [18, 18]], (p) => p.minor, (p) => p.casing),
    roadLayers('secondary', ROAD_CLASSES.secondary, 8, [[8, 0.5], [13, 2.5], [18, 20]], (p) => p.secondary, (p) => p.casing),
    roadLayers('primary', ROAD_CLASSES.primary, 6, [[6, 0.5], [12, 3], [18, 22]], (p) => p.primary, (p) => p.casing),
    roadLayers('trunk', ROAD_CLASSES.trunk, 5, [[5, 0.6], [12, 3.5], [18, 24]], (p) => p.trunk, (p) => p.motorwayCasing),
    roadLayers('motorway', ROAD_CLASSES.motorway, 4, [[4, 0.6], [12, 4], [18, 26]], (p) => p.motorway, (p) => p.motorwayCasing),
  ],
};

const DIVISIONS: ThemeLayers = {
  theme: 'divisions',
  layers: [
    (s, p) => ({
      id: `${s.id}-boundary-region`,
      type: 'line',
      source: s.id,
      'source-layer': 'division_boundary',
      minzoom: 3,
      filter: ['all', ['==', ['get', 'subtype'], 'region'], ['!=', ['get', 'class'], 'maritime']],
      paint: {
        'line-color': p.boundaryRegion,
        'line-width': lerp([
          [3, 0.5],
          [10, 1.5],
        ]),
        'line-dasharray': ['literal', [3, 2]],
      },
    }),
    (s, p) => ({
      id: `${s.id}-boundary-country`,
      type: 'line',
      source: s.id,
      'source-layer': 'division_boundary',
      filter: ['all', ['==', ['get', 'subtype'], 'country'], ['!=', ['get', 'class'], 'maritime']],
      paint: {
        'line-color': p.boundaryCountry,
        'line-width': lerp([
          [0, 0.6],
          [10, 2.5],
        ]),
      },
    }),
  ],
};

const ADDRESSES: ThemeLayers = {
  theme: 'addresses',
  layers: [
    (s, p) => ({
      id: `${s.id}-address`,
      type: 'symbol',
      source: s.id,
      'source-layer': 'address',
      minzoom: 17,
      layout: {
        'text-field': ['to-string', ['coalesce', ['get', 'number'], '']],
        'text-font': FONT_REGULAR,
        'text-size': 10,
      },
      paint: { 'text-color': p.address, 'text-halo-color': p.halo, 'text-halo-width': 1 },
    }),
  ],
};

const ROAD_LABELS: ThemeLayers = {
  theme: 'transportation',
  layers: [
    (s, p) => ({
      id: `${s.id}-road-label`,
      type: 'symbol',
      source: s.id,
      'source-layer': 'segment',
      minzoom: 13,
      filter: ['all', ['==', ['get', 'subtype'], 'road'], ['!', classIn(ROAD_CLASSES.path)]],
      layout: {
        'symbol-placement': 'line',
        'text-field': NAME,
        'text-font': FONT_REGULAR,
        'text-size': lerp([
          [13, 10],
          [18, 14],
        ]),
        'text-max-angle': 30,
      },
      paint: { 'text-color': p.textMuted, 'text-halo-color': p.halo, 'text-halo-width': 1.5 },
    }),
  ],
};

const WATER_LABELS: ThemeLayers = {
  theme: 'base',
  layers: [
    (s, p) => ({
      id: `${s.id}-water-label`,
      type: 'symbol',
      source: s.id,
      'source-layer': 'water',
      filter: ['all', ['==', ['geometry-type'], 'Point'], ['has', '@name']],
      layout: { 'text-field': NAME, 'text-font': FONT_ITALIC, 'text-size': 12, 'text-max-width': 8 },
      paint: { 'text-color': p.waterText, 'text-halo-color': p.halo, 'text-halo-width': 1 },
    }),
  ],
};

const PLACES: ThemeLayers = {
  theme: 'places',
  layers: [
    (s, p) => ({
      id: `${s.id}-place-dot`,
      type: 'circle',
      source: s.id,
      'source-layer': 'place',
      minzoom: 16,
      filter: ['all', ['>=', ['coalesce', ['get', 'confidence'], 1], 0.5], ['==', placeGroupExpression(), 'other']],
      paint: {
        'circle-radius': 3,
        'circle-color': p.placeDot,
        'circle-stroke-color': p.halo,
        'circle-stroke-width': 1,
      },
    }),
    (s, p) => ({
      id: `${s.id}-place-label`,
      type: 'symbol',
      source: s.id,
      'source-layer': 'place',
      minzoom: 17,
      filter: ['all', ['>=', ['coalesce', ['get', 'confidence'], 1], 0.5], ['==', placeGroupExpression(), 'other']],
      layout: {
        'text-field': NAME,
        'text-font': FONT_REGULAR,
        'text-size': 11,
        'text-anchor': 'top',
        'text-offset': [0, 0.6],
        'text-max-width': 8,
        'text-optional': true,
      },
      paint: { 'text-color': p.textMuted, 'text-halo-color': p.halo, 'text-halo-width': 1.2 },
    }),
    (s, p) => ({
      id: `${s.id}-place-emergency`,
      type: 'symbol',
      source: s.id,
      'source-layer': 'place',
      minzoom: 12,
      filter: ['all', ['>=', ['coalesce', ['get', 'confidence'], 1], 0.5], ['!=', placeGroupExpression(), 'other']],
      layout: {
        'icon-image': ['concat', 'harbor-', placeGroupExpression()],
        'icon-size': ['interpolate', ['linear'], ['zoom'], 12, 0.7, 16, 1],
        'icon-allow-overlap': false,
        'symbol-sort-key': ['match', placeGroupExpression(), ...GROUP_ORDER.flatMap((g, i) => [g, i]), 99] as ExpressionSpecification,
        'text-field': ['step', ['zoom'], '', 14, NAME],
        'text-font': FONT_BOLD,
        'text-size': 11,
        'text-anchor': 'top',
        'text-offset': [0, 1.1],
        'text-max-width': 9,
        'text-optional': true,
      },
      paint: {
        'text-color': ['match', placeGroupExpression(), ...GROUP_ORDER.flatMap((g) => [g, GROUPS[g].color]), p.text] as ExpressionSpecification,
        'text-halo-color': p.halo,
        'text-halo-width': 1.4,
      },
    }),
  ],
};

const DIVISION_LABELS: ThemeLayers = {
  theme: 'divisions',
  layers: [
    (s, p) => ({
      id: `${s.id}-division-label`,
      type: 'symbol',
      source: s.id,
      'source-layer': 'division',
      filter: ['match', ['get', 'subtype'], ['country', 'region', 'county', 'locality', 'neighborhood'], true, false],
      layout: {
        'text-field': NAME,
        'text-font': ['match', ['get', 'subtype'], ['country', 'region'], ['literal', FONT_BOLD], ['literal', FONT_REGULAR]],
        // Zoom has to be the outer expression, so each stop picks a size by subtype.
        'text-size': [
          'interpolate',
          ['linear'],
          ['zoom'],
          ...[
            [2, 11, 10, 11],
            [6, 16, 12, 11],
            [8, 16, 14, 11],
            [14, 16, 14, 16],
          ].flatMap(([zoom, country, region, locality]) => [
            zoom,
            ['match', ['get', 'subtype'], 'country', country, 'region', region, 'locality', locality, 11],
          ]),
        ] as ExpressionSpecification,
        'text-transform': ['match', ['get', 'subtype'], ['country', 'region'], 'uppercase', 'none'],
        'text-letter-spacing': ['match', ['get', 'subtype'], ['country', 'region'], 0.08, 0],
        'text-max-width': 8,
        'symbol-sort-key': ['-', 0, ['coalesce', ['get', 'population'], 0]],
        visibility: 'visible',
      },
      minzoom: 2,
      paint: {
        'text-color': ['match', ['get', 'subtype'], ['county', 'neighborhood'], p.textMuted, p.text],
        'text-halo-color': p.halo,
        'text-halo-width': 1.5,
      },
    }),
  ],
};

/** Back to front. Labels come last so they draw over every source. */
const ORDER: ThemeLayers[] = [BASE, BUILDINGS, TRANSPORTATION, DIVISIONS, ADDRESSES, ROAD_LABELS, WATER_LABELS, PLACES, DIVISION_LABELS];

export interface StyleInput {
  overview: MapSource | null;
  regions: MapSource[];
  theme: ThemeName;
  /** Resolves a tile URL from the API, which is root-relative, to the absolute URL pmtiles.js needs. */
  resolveUrl?: (url: string) => string;
  name?: string;
}

function collectSources(input: StyleInput): { sources: StyleSource[]; specs: Record<string, SourceSpecification> } {
  const resolve = input.resolveUrl ?? ((u: string) => u);
  const sources: StyleSource[] = [];
  const specs: Record<string, SourceSpecification> = {};
  const all = [...(input.overview ? [input.overview] : []), ...input.regions];
  all.forEach((map, i) => {
    if (map.state === 'offline') return;
    for (const file of map.files) {
      const id = `${map.kind}-${i}-${file.theme}`;
      sources.push({ id, kind: map.kind, theme: file.theme, maxZoom: map.max_zoom });
      specs[id] = { type: 'vector', url: `pmtiles://${resolve(file.url)}` };
    }
  });
  return { sources, specs };
}

/**
 * Builds a MapLibre style from the stocked Overture extracts: the world overview underneath, then each region, with
 * the same layers for every source so regions blend into the overview.
 */
export function buildStyle(input: StyleInput): StyleSpecification {
  const palette = input.theme === 'dark' ? DARK : LIGHT;
  const { sources, specs } = collectSources(input);
  const layers: LayerSpecification[] = [
    { id: 'background', type: 'background', paint: { 'background-color': palette.background } },
  ];
  for (const group of ORDER) {
    for (const template of group.layers) {
      for (const source of sources) {
        if (source.theme !== group.theme) continue;
        const made = template(source, palette);
        if (made) layers.push(...(Array.isArray(made) ? made : [made]));
      }
    }
  }
  return {
    version: 8,
    name: input.name ?? `Snug Harbor ${input.theme}`,
    metadata: { 'restock:theme': input.theme },
    sources: specs,
    layers,
  };
}

/** The `text-font` names a style uses, for registering bundled font faces. */
/**
 * The font stack for labels the portal draws over a style: the heaviest face the style already uses, so glyph
 * requests only ask for fonts its glyph server has.
 */
export function overlayFont(style: Pick<StyleSpecification, 'layers'>): string[] {
  const names = [...textFonts(style)];
  const pick =
    names.find((n) => /bold|black|heavy/i.test(n)) ??
    names.find((n) => /medium/i.test(n)) ??
    names.find((n) => !/italic|oblique/i.test(n)) ??
    names[0];
  return pick ? [pick] : FONT_BOLD;
}

export function textFonts(style: Pick<StyleSpecification, 'layers'>): Set<string> {
  const names = new Set<string>();
  const add = (list: unknown[]) => {
    for (const name of list) if (typeof name === 'string') names.add(name);
  };
  const visit = (value: unknown, top: boolean) => {
    if (!Array.isArray(value) || !value.length) return;
    if (top && value.every((v) => typeof v === 'string') && !isExpressionName(value[0] as string)) add(value);
    else if (value[0] === 'literal' && Array.isArray(value[1])) add(value[1] as unknown[]);
    else for (const v of value.slice(1)) visit(v, false);
  };
  for (const layer of style.layers) {
    if (layer.type !== 'symbol') continue;
    const font = layer.layout?.['text-font'];
    if (font === undefined) {
      if (layer.layout?.['text-field'] !== undefined) {
        names.add('Open Sans Regular');
        names.add('Arial Unicode MS Regular');
      }
      continue;
    }
    visit(font, true);
  }
  return names;
}

function isExpressionName(name: string): boolean {
  return ['literal', 'match', 'case', 'step', 'coalesce', 'get', 'interpolate', 'let', 'var', 'concat', 'array'].includes(
    name,
  );
}
