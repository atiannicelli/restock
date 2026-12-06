import type { BBox, EmergencyGroup } from '../api/types';
import { GROUPS } from './groups';

/** The map-related parameters of a `#/maps` link. */
export interface MapParams {
  q: string;
  place: string;
  group: EmergencyGroup | null;
  near: string;
  lat: number | null;
  lon: number | null;
  zoom: number | null;
  label: string;
  bbox: BBox | null;
  style: string;
}

function num(value: string | null): number | null {
  if (value === null || value.trim() === '') return null;
  const n = Number(value);
  return Number.isFinite(n) ? n : null;
}

export function readParams(params: URLSearchParams): MapParams {
  const lat = num(params.get('lat'));
  const lon = num(params.get('lon'));
  const valid = lat !== null && lon !== null && Math.abs(lat) <= 90 && Math.abs(lon) <= 180;
  const bboxParts = (params.get('bbox') ?? '').split(',').map((v) => num(v));
  const bbox =
    bboxParts.length === 4 && bboxParts.every((v) => v !== null) ? (bboxParts as unknown as BBox) : null;
  const group = params.get('group');
  return {
    q: params.get('q')?.trim() ?? '',
    place: params.get('place') ?? '',
    group: group && group in GROUPS ? (group as EmergencyGroup) : null,
    near: params.get('near') ?? '',
    lat: valid ? lat : null,
    lon: valid ? lon : null,
    zoom: num(params.get('zoom')),
    label: params.get('label') ?? '',
    bbox,
    style: params.get('style') ?? '',
  };
}
