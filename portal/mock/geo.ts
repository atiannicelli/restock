import type { Feature, FeatureCollection, Geometry, LineString, Polygon, Position } from 'geojson';
import type { EmergencyGroup } from '../src/api/types';
import { GROUPS } from '../src/map/groups.ts';

/**
 * A small synthetic Burlington, Vermont: the waterfront on Lake Champlain, the downtown grid, a few emergency places
 * and addresses. It's drawn roughly where the real city is so the map looks plausible, but the names and data are made
 * up for development and tests.
 */

export const CENTER = { lat: 44.4759, lon: -73.2121 };
export const REGION_BBOX: [number, number, number, number] = [-73.35, 44.4, -73.1, 44.56];

let seed = 20260118;
function random(): number {
  seed = (seed * 1664525 + 1013904223) % 4294967296;
  return seed / 4294967296;
}

export function hash(text: string): number {
  let h = 2166136261;
  for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 16777619) >>> 0;
  return h;
}

/** A stable UUID-shaped GERS id for a name. */
export function gersId(name: string): string {
  const hex = [0, 1, 2, 3]
    .map((i) => hash(`${name}#${i}`).toString(16).padStart(8, '0'))
    .join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-4${hex.slice(13, 16)}-8${hex.slice(17, 20)}-${hex.slice(20, 32)}`;
}

const SHORE: Position[] = [
  [-73.27, 44.56],
  [-73.265, 44.53],
  [-73.255, 44.51],
  [-73.247, 44.5],
  [-73.236, 44.492],
  [-73.228, 44.485],
  [-73.2225, 44.478],
  [-73.2215, 44.47],
  [-73.226, 44.462],
  [-73.232, 44.455],
  [-73.238, 44.448],
  [-73.236, 44.44],
  [-73.23, 44.43],
  [-73.235, 44.42],
  [-73.245, 44.4],
];

const LAKE: Polygon = {
  type: 'Polygon',
  coordinates: [[...SHORE, [-73.4, 44.4], [-73.4, 44.56], SHORE[0]!]],
};

function feature<G extends Geometry>(geometry: G, properties: Record<string, unknown>): Feature<G> {
  return { type: 'Feature', geometry, properties };
}

function line(coords: Position[], properties: Record<string, unknown>): Feature<LineString> {
  return feature({ type: 'LineString', coordinates: coords }, properties);
}

function box(west: number, south: number, east: number, north: number): Polygon {
  return {
    type: 'Polygon',
    coordinates: [
      [
        [west, south],
        [east, south],
        [east, north],
        [west, north],
        [west, south],
      ],
    ],
  };
}

interface Street {
  name: string;
  cls: string;
  coords: Position[];
  /** Whether addresses are generated along it. */
  addresses?: boolean;
}

const STREETS: Street[] = [
  { name: 'Church Street', cls: 'pedestrian', coords: [[-73.2127, 44.4745], [-73.2127, 44.4808]], addresses: true },
  { name: 'Saint Paul Street', cls: 'residential', coords: [[-73.2145, 44.4708], [-73.2145, 44.4790]] },
  { name: 'Pine Street', cls: 'secondary', coords: [[-73.2140, 44.4708], [-73.2138, 44.4600], [-73.2130, 44.4450]], addresses: true },
  { name: 'South Winooski Avenue', cls: 'secondary', coords: [[-73.2100, 44.4650], [-73.2100, 44.4810]] },
  { name: 'Union Street', cls: 'residential', coords: [[-73.2065, 44.4680], [-73.2065, 44.4840]] },
  { name: 'Willard Street', cls: 'tertiary', coords: [[-73.2035, 44.4650], [-73.2035, 44.4860]] },
  { name: 'South Prospect Street', cls: 'residential', coords: [[-73.2000, 44.4650], [-73.2000, 44.4800]] },
  { name: 'Battery Street', cls: 'tertiary', coords: [[-73.2195, 44.4700], [-73.2195, 44.4830]] },
  { name: 'Main Street', cls: 'primary', coords: [[-73.2210, 44.4760], [-73.2050, 44.4760], [-73.1900, 44.4765], [-73.1700, 44.4770]], addresses: true },
  { name: 'College Street', cls: 'residential', coords: [[-73.2210, 44.4775], [-73.1960, 44.4775]] },
  { name: 'Bank Street', cls: 'residential', coords: [[-73.2195, 44.4785], [-73.2100, 44.4785]] },
  { name: 'Cherry Street', cls: 'residential', coords: [[-73.2195, 44.4795], [-73.2065, 44.4795]] },
  { name: 'Pearl Street', cls: 'secondary', coords: [[-73.2210, 44.4805], [-73.2000, 44.4805], [-73.1940, 44.4810]], addresses: true },
  { name: 'Colchester Avenue', cls: 'secondary', coords: [[-73.1940, 44.4810], [-73.1850, 44.4860], [-73.1800, 44.4900]] },
  { name: 'North Avenue', cls: 'secondary', coords: [[-73.2190, 44.4815], [-73.2260, 44.4890], [-73.2360, 44.5000], [-73.2450, 44.5150]], addresses: true },
  { name: 'North Street', cls: 'residential', coords: [[-73.2200, 44.4850], [-73.2050, 44.4850]] },
  { name: 'Shelburne Road', cls: 'primary', coords: [[-73.2085, 44.4650], [-73.2090, 44.4500], [-73.2110, 44.4350], [-73.2150, 44.4100]] },
  { name: 'Flynn Avenue', cls: 'residential', coords: [[-73.2240, 44.4560], [-73.2090, 44.4555]] },
  { name: 'Lake Street', cls: 'residential', coords: [[-73.2210, 44.4700], [-73.2200, 44.4800]] },
  { name: 'Waterfront Path', cls: 'cycleway', coords: [[-73.2240, 44.4600], [-73.2228, 44.4700], [-73.2235, 44.4800], [-73.2300, 44.4900], [-73.2400, 44.5000]] },
  { name: 'Interstate 89', cls: 'motorway', coords: [[-73.1800, 44.4000], [-73.1750, 44.4400], [-73.1700, 44.4700], [-73.1650, 44.5000], [-73.1550, 44.5400]] },
  { name: 'Interstate 189', cls: 'motorway', coords: [[-73.1760, 44.4430], [-73.1950, 44.4440], [-73.2090, 44.4450]] },
  { name: 'Williston Road', cls: 'primary', coords: [[-73.1900, 44.4765], [-73.1600, 44.4680], [-73.1200, 44.4600]] },
];

const RESIDENTIAL = ['Maple Street', 'King Street', 'Howard Street', 'Locust Street', 'Spruce Street', 'Ledge Road'];

function grid(): Street[] {
  const streets: Street[] = [];
  RESIDENTIAL.forEach((name, i) => {
    const lat = 44.4735 - i * 0.0022;
    streets.push({ name, cls: 'residential', coords: [[-73.2200, lat], [-73.1960, lat]] });
  });
  ['Elmwood Avenue', 'Intervale Avenue', 'Archibald Street', 'Manhattan Drive'].forEach((name, i) => {
    const lat = 44.4870 + i * 0.0025;
    streets.push({ name, cls: 'residential', coords: [[-73.2250 + i * 0.002, lat], [-73.2020, lat]] });
  });
  return streets;
}

export const ALL_STREETS = [...STREETS, ...grid()];

export interface PlaceFixture {
  id: string;
  name: string;
  category: string;
  alternate: string[];
  group: EmergencyGroup | null;
  lat: number;
  lon: number;
  street?: string;
  number?: string;
  phone?: string;
  website?: string;
  confidence: number;
}

const PLACE_ROWS: [string, string, number, number, string?, string?][] = [
  ['Lakeview Medical Center', 'hospital', 44.479, -73.1945, '111', 'Colchester Avenue'],
  ['North Avenue Urgent Care', 'urgent_care_clinic', 44.4905, -73.233, '480', 'North Avenue'],
  ['Church Street Pharmacy', 'pharmacy', 44.4775, -73.2129, '75', 'Church Street'],
  ['Pine Street Pharmacy', 'pharmacy', 44.465, -73.2142, '402', 'Pine Street'],
  ['Hill Section Family Practice', 'family_practice', 44.472, -73.2002, '30', 'South Prospect Street'],
  ['Burlington Police Department', 'police_department', 44.4818, -73.2198, '1', 'North Avenue'],
  ['Fire Station 1', 'fire_department', 44.4768, -73.2102, '136', 'South Winooski Avenue'],
  ['Fire Station 2', 'fire_department', 44.459, -73.2105, '520', 'Shelburne Road'],
  ['Lake Street Emergency Shelter', 'emergency_shelter', 44.4745, -73.2204, '20', 'Lake Street'],
  ['Waterfront Drinking Water Station', 'drinking_water_dispenser', 44.4762, -73.223],
  ['Champlain Food Shelf', 'food_banks', 44.4835, -73.2152, '228', 'North Winooski Avenue'],
  ['City Market Co-op', 'grocery_store', 44.4755, -73.2092, '82', 'South Winooski Avenue'],
  ['Shelburne Road Supermarket', 'supermarket', 44.456, -73.2083, '700', 'Shelburne Road'],
  ['Riverside Fuel', 'gas_station', 44.487, -73.1992, '190', 'Colchester Avenue'],
  ['Pine Street Hardware', 'hardware_store', 44.4601, -73.2133, '600', 'Pine Street'],
  ['Lakefront Hotel', 'hotel', 44.4771, -73.2198, '25', 'Cherry Street'],
  ['Miller Community Center', 'community_center', 44.492, -73.229, '130', 'Gosse Court'],
  ['City Hall', 'town_hall', 44.4766, -73.2131, '149', 'Church Street'],
  ['Lake Effect Coffee', 'cafe', 44.4782, -73.2125, '110', 'Church Street'],
  ['Old North End Bakery', 'bakery', 44.4858, -73.2148, '300', 'North Street'],
  ['Free Public Library', 'library', 44.4787, -73.2118, '235', 'College Street'],
  ['Battery Park', 'park', 44.4815, -73.2205],
  ['Waterfront Park', 'park', 44.4795, -73.2225],
  ['Main Street Diner', 'restaurant', 44.4762, -73.2075, '160', 'Main Street'],
  ['Champlain Bike Shop', 'bicycle_shop', 44.4745, -73.2142, '41', 'Saint Paul Street'],
  ['Union Station', 'train_station', 44.4758, -73.2203, '1', 'Main Street'],
];

function alternatesFor(category: string): string[] {
  const group = groupOf(category);
  if (!group) return [];
  return GROUPS[group].categories.filter((c) => c !== category).slice(0, 1);
}

export function groupOf(category: string): EmergencyGroup | null {
  for (const [group, info] of Object.entries(GROUPS) as [EmergencyGroup, (typeof GROUPS)[EmergencyGroup]][]) {
    if (info.categories.includes(category)) return group;
  }
  return null;
}

export const PLACES: PlaceFixture[] = PLACE_ROWS.map(([name, category, lat, lon, number, street]) => ({
  id: gersId(name),
  name,
  category,
  alternate: alternatesFor(category),
  group: groupOf(category),
  lat,
  lon,
  number,
  street,
  phone: `+1 802 555 ${String(hash(name) % 10000).padStart(4, '0')}`,
  website: name.includes('Medical') || name.includes('Library') ? `https://example.org/${name.toLowerCase().replace(/\W+/g, '-')}` : undefined,
  confidence: 0.75 + (hash(name) % 25) / 100,
}));

export interface AddressFixture {
  id: string;
  number: string;
  street: string;
  lat: number;
  lon: number;
}

function along(coords: Position[], t: number): Position {
  const lengths = coords.slice(1).map((p, i) => Math.hypot(p[0]! - coords[i]![0]!, p[1]! - coords[i]![1]!));
  let d = t * lengths.reduce((a, b) => a + b, 0);
  for (let i = 0; i < lengths.length; i++) {
    if (d <= lengths[i]!) {
      const f = d / lengths[i]!;
      const a = coords[i]!;
      const b = coords[i + 1]!;
      return [a[0]! + (b[0]! - a[0]!) * f, a[1]! + (b[1]! - a[1]!) * f];
    }
    d -= lengths[i]!;
  }
  return coords[coords.length - 1]!;
}

function makeAddresses(): AddressFixture[] {
  const out: AddressFixture[] = [];
  for (const street of ALL_STREETS) {
    if (!street.addresses) continue;
    for (let i = 0; i < 14; i++) {
      const [lon, lat] = along(street.coords, (i + 0.5) / 14);
      const side = i % 2 === 0 ? 1 : -1;
      const number = String(10 + i * 12 + (i % 2));
      out.push({
        id: gersId(`${number} ${street.name}`),
        number,
        street: street.name,
        lat: lat! + side * 0.00012,
        lon: lon! + side * 0.00012,
      });
    }
  }
  for (const place of PLACES) {
    if (place.number && place.street && !out.some((a) => a.number === place.number && a.street === place.street)) {
      out.push({ id: gersId(`${place.number} ${place.street}`), number: place.number, street: place.street, lat: place.lat, lon: place.lon });
    }
  }
  return out;
}

export const ADDRESSES = makeAddresses();

export interface DivisionFixture {
  id: string;
  name: string;
  subtype: 'country' | 'region' | 'county' | 'locality' | 'neighborhood';
  lat: number;
  lon: number;
  bbox: [number, number, number, number];
  population?: number;
  parent?: string;
}

export const DIVISIONS: DivisionFixture[] = [
  { id: gersId('United States'), name: 'United States', subtype: 'country', lat: 39.8, lon: -98.6, bbox: [-125, 24.5, -66.9, 49.4], population: 331000000 },
  { id: gersId('Vermont'), name: 'Vermont', subtype: 'region', lat: 44.0, lon: -72.7, bbox: [-73.44, 42.73, -71.46, 45.02], population: 643000, parent: 'United States' },
  { id: gersId('Chittenden County'), name: 'Chittenden County', subtype: 'county', lat: 44.46, lon: -73.08, bbox: [-73.36, 44.2, -72.8, 44.72], population: 168000, parent: 'Vermont' },
  { id: gersId('Burlington'), name: 'Burlington', subtype: 'locality', lat: 44.4759, lon: -73.2121, bbox: [-73.276, 44.445, -73.176, 44.535], population: 44700, parent: 'Chittenden County' },
  { id: gersId('South Burlington'), name: 'South Burlington', subtype: 'locality', lat: 44.4669, lon: -73.1709, bbox: [-73.24, 44.42, -73.1, 44.48], population: 20300, parent: 'Chittenden County' },
  { id: gersId('Winooski'), name: 'Winooski', subtype: 'locality', lat: 44.4914, lon: -73.1857, bbox: [-73.2, 44.485, -73.17, 44.5], population: 7900, parent: 'Chittenden County' },
  { id: gersId('Old North End'), name: 'Old North End', subtype: 'neighborhood', lat: 44.4865, lon: -73.2155, bbox: [-73.222, 44.481, -73.205, 44.492], parent: 'Burlington' },
  { id: gersId('South End'), name: 'South End', subtype: 'neighborhood', lat: 44.458, lon: -73.214, bbox: [-73.225, 44.445, -73.205, 44.468], parent: 'Burlington' },
];

function buildingsFor(): Feature<Polygon>[] {
  const out: Feature<Polygon>[] = [];
  for (let lat = 44.4555; lat < 44.4905; lat += 0.0011) {
    for (let lon = -73.2215; lon < -73.1945; lon += 0.0009) {
      if (inLake(lon, lat) || random() < 0.35) continue;
      const w = 0.00025 + random() * 0.00035;
      const h = 0.00018 + random() * 0.00025;
      const x = lon + random() * 0.0003;
      const y = lat + random() * 0.0004;
      if (nearStreet(x + w / 2, y + h / 2)) continue;
      out.push(feature(box(x, y, x + w, y + h), { height: Math.round(6 + random() * 18), subtype: 'residential' }));
    }
  }
  return out;
}

function inLake(lon: number, lat: number): boolean {
  for (let i = 0; i < SHORE.length - 1; i++) {
    const [x1, y1] = SHORE[i]!;
    const [x2, y2] = SHORE[i + 1]!;
    if (lat <= y1! && lat >= y2!) {
      const f = (lat - y1!) / (y2! - y1!);
      return lon < x1! + (x2! - x1!) * f + 0.0006;
    }
  }
  return false;
}

function nearStreet(lon: number, lat: number): boolean {
  return ALL_STREETS.some((s) =>
    s.coords.slice(1).some((b, i) => {
      const a = s.coords[i]!;
      const [ax, ay, bx, by] = [a[0]!, a[1]!, b[0]!, b[1]!];
      const len = (bx - ax) ** 2 + (by - ay) ** 2;
      const t = len ? Math.max(0, Math.min(1, ((lon - ax) * (bx - ax) + (lat - ay) * (by - ay)) / len)) : 0;
      return Math.hypot(lon - (ax + t * (bx - ax)), lat - (ay + t * (by - ay))) < 0.00022;
    }),
  );
}

function fc(features: Feature[]): FeatureCollection {
  return { type: 'FeatureCollection', features };
}

/** GeoJSON per tile layer per theme for the region. */
export function regionLayers(): Record<string, Record<string, FeatureCollection>> {
  const placesJson = PLACES.map((p) =>
    feature(
      { type: 'Point', coordinates: [p.lon, p.lat] },
      {
        '@name': p.name,
        categories: JSON.stringify({ primary: p.category, alternate: p.alternate }),
        basic_category: p.category,
        confidence: p.confidence,
        id: p.id,
      },
    ),
  );
  return {
    base: {
      water: fc([
        feature(LAKE, { '@name': 'Lake Champlain', class: 'lake', subtype: 'lake', is_salt: false }),
        line(
          [[-73.18, 44.49], [-73.2, 44.5], [-73.215, 44.515], [-73.24, 44.525], [-73.265, 44.535]],
          { '@name': 'Winooski River', class: 'river', subtype: 'river', is_intermittent: false },
        ),
        line([[-73.19, 44.43], [-73.205, 44.438], [-73.226, 44.44]], { '@name': 'Potash Brook', class: 'stream', subtype: 'stream', is_intermittent: true }),
      ]),
      land_use: fc([
        feature(box(-73.2215, 44.4805, -73.219, 44.4828), { '@name': 'Battery Park', subtype: 'park', class: 'park' }),
        feature(box(-73.2232, 44.4783, -73.2213, 44.481), { '@name': 'Waterfront Park', subtype: 'park', class: 'park' }),
        feature(box(-73.2135, 44.4762, -73.2118, 44.4772), { '@name': 'City Hall Park', subtype: 'park', class: 'park' }),
        feature(box(-73.238, 44.441, -73.229, 44.448), { '@name': 'Oakledge Park', subtype: 'park', class: 'park' }),
        feature(box(-73.2, 44.4725, -73.188, 44.4795), { '@name': 'University Campus', subtype: 'education', class: 'university' }),
        feature(box(-73.1965, 44.4782, -73.1925, 44.4802), { '@name': 'Lakeview Medical Center', subtype: 'medical', class: 'hospital' }),
        feature(box(-73.24, 44.49, -73.232, 44.497), { '@name': 'Lakeview Cemetery', subtype: 'cemetery', class: 'cemetery' }),
        feature(box(-73.218, 44.452, -73.21, 44.458), { '@name': 'South End Arts District', subtype: 'industrial', class: 'industrial' }),
      ]),
      land: fc([
        feature(box(-73.19, 44.5, -73.16, 44.53), { subtype: 'forest', class: 'wood' }),
        feature(box(-73.215, 44.495, -73.195, 44.505), { '@name': 'Intervale', subtype: 'grass', class: 'meadow' }),
        feature(box(-73.16, 44.41, -73.12, 44.44), { subtype: 'forest', class: 'forest' }),
      ]),
    },
    buildings: { building: fc(buildingsFor()) },
    transportation: {
      segment: fc([
        ...ALL_STREETS.map((s) => line(s.coords, { '@name': s.name, class: s.cls, subtype: 'road' })),
        line([[-73.2205, 44.44], [-73.2208, 44.47], [-73.2203, 44.48], [-73.218, 44.5], [-73.21, 44.53]], { class: 'standard_gauge', subtype: 'rail', '@name': 'Vermont Railway' }),
      ]),
    },
    places: { place: fc(placesJson) },
    addresses: {
      address: fc(
        ADDRESSES.map((a) =>
          feature({ type: 'Point', coordinates: [a.lon, a.lat] }, { number: a.number, street: a.street, postcode: '05401', postal_city: 'Burlington', country: 'US' }),
        ),
      ),
    },
    divisions: {
      division: fc(
        DIVISIONS.filter((d) => d.subtype !== 'country' && d.subtype !== 'region').map((d) =>
          feature({ type: 'Point', coordinates: [d.lon, d.lat] }, { '@name': d.name, subtype: d.subtype, country: 'US', population: d.population ?? 0 }),
        ),
      ),
      division_boundary: fc([
        line([[-73.34, 44.4], [-73.33, 44.48], [-73.335, 44.56]], { subtype: 'region', class: 'land' }),
      ]),
    },
  };
}

const NORTH_AMERICA: Position[] = [
  [-168, 65], [-141, 70], [-110, 73], [-85, 70], [-80, 63], [-65, 60], [-55, 52], [-66, 45], [-70, 42], [-75, 38],
  [-76, 35], [-81, 31], [-80, 25], [-82, 27], [-84, 30], [-90, 29], [-97, 26], [-97, 22], [-87, 21], [-88, 16],
  [-83, 15], [-77, 8], [-80, 8], [-86, 12], [-92, 15], [-105, 20], [-110, 23], [-115, 30], [-117, 33], [-124, 40],
  [-124, 48], [-130, 55], [-140, 60], [-152, 58], [-165, 60], [-168, 65],
];

/** A coarse world for the overview at low zooms: ocean around North America, a few lakes, borders and highways. */
export function overviewLayers(): Record<string, Record<string, FeatureCollection>> {
  const ocean: Polygon = {
    type: 'Polygon',
    coordinates: [
      [[-180, -85], [180, -85], [180, 85], [-180, 85], [-180, -85]],
      [...NORTH_AMERICA].reverse(),
    ],
  };
  const lake = (name: string, coords: Position[]) =>
    feature({ type: 'Polygon', coordinates: [[...coords, coords[0]!]] }, { '@name': name, class: 'lake', subtype: 'lake' });
  return {
    base: {
      water: fc([
        feature(ocean, { '@name': 'Atlantic Ocean', class: 'ocean', subtype: 'ocean', is_salt: true }),
        lake('Lake Champlain', [[-73.42, 45.0], [-73.3, 44.9], [-73.25, 44.5], [-73.3, 44.0], [-73.4, 43.6], [-73.42, 44.4]]),
        lake('Lake Ontario', [[-79.8, 43.3], [-76.2, 43.4], [-76.3, 44.2], [-79.3, 43.7]]),
        lake('Lake Erie', [[-83.4, 41.7], [-79.0, 42.8], [-78.9, 42.9], [-81.2, 42.7], [-83.1, 42.1]]),
        lake('Lake Michigan', [[-87.5, 41.6], [-86.3, 42.4], [-86.0, 45.0], [-85.0, 46.0], [-87.8, 45.5], [-87.9, 43.0]]),
        lake('Lake Huron', [[-82.4, 43.0], [-81.7, 45.0], [-80.0, 45.8], [-84.0, 46.0], [-84.2, 45.0], [-83.0, 44.0]]),
        lake('Lake Superior', [[-92.1, 46.7], [-84.5, 46.5], [-84.6, 47.5], [-88.0, 48.9], [-90.0, 47.9]]),
      ]),
    },
    transportation: {
      segment: fc([
        line([[-73.18, 42.7], [-72.6, 43.6], [-72.7, 44.2], [-73.17, 44.47], [-73.08, 45.0]], { '@name': 'Interstate 89', class: 'motorway', subtype: 'road' }),
        line([[-73.75, 42.65], [-73.6, 43.4], [-73.45, 44.7], [-73.45, 45.0]], { '@name': 'Interstate 87', class: 'motorway', subtype: 'road' }),
        line([[-87.6, 41.9], [-81.7, 41.5], [-78.9, 42.9], [-76.1, 43.0], [-73.75, 42.65], [-71.1, 42.35]], { '@name': 'Interstate 90', class: 'motorway', subtype: 'road' }),
        line([[-72.5, 42.1], [-72.55, 43.0], [-72.0, 44.4], [-71.9, 45.0]], { '@name': 'Interstate 91', class: 'motorway', subtype: 'road' }),
      ]),
    },
    divisions: {
      division: fc(
        DIVISIONS.filter((d) => d.subtype !== 'neighborhood').map((d) =>
          feature({ type: 'Point', coordinates: [d.lon, d.lat] }, { '@name': d.name, subtype: d.subtype, country: 'US', population: d.population ?? 0 }),
        ),
      ),
      division_boundary: fc([
        line([[-123.3, 49.0], [-95.2, 49.0], [-89.6, 48.0], [-84.6, 46.5], [-82.4, 43.0], [-79.0, 43.2], [-76.5, 44.2], [-74.7, 45.0], [-71.5, 45.0], [-69.2, 47.4], [-67.8, 47.1], [-67.0, 45.0]], { subtype: 'country', class: 'land' }),
        line([[-73.34, 45.01], [-73.43, 44.0], [-73.25, 43.5], [-73.26, 42.75], [-72.46, 42.73], [-72.5, 43.4], [-72.0, 44.3], [-71.5, 45.01]], { subtype: 'region', class: 'land' }),
      ]),
    },
  };
}

export const OVERVIEW_BBOX: [number, number, number, number] = [-180, -85, 180, 85];
