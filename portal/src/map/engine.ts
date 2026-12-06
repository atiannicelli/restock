import type { StyleSpecification } from '@maplibre/maplibre-gl-style-spec';
import { addProtocol, Map as MapLibreMap, setWorkerUrl, type MapOptions } from 'maplibre-gl';
import workerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url';
import { Protocol } from 'pmtiles';
import 'maplibre-gl/dist/maplibre-gl.css';
import { drawIcon, iconSpec } from './icons';
import { prepareStyle } from './prepare';

let initialised = false;

function init(): void {
  if (initialised) return;
  initialised = true;
  setWorkerUrl(new URL(workerUrl, location.href).href);
  const protocol = new Protocol();
  addProtocol('pmtiles', protocol.tile);
}

export function createMap(options: Omit<MapOptions, 'style'> & { style: StyleSpecification }): MapLibreMap {
  init();
  const map = new MapLibreMap({
    attributionControl: false,
    maxPitch: 0,
    dragRotate: false,
    pitchWithRotate: false,
    ...options,
    style: prepareStyle(options.style),
  });
  map.touchZoomRotate.disableRotation();
  map.keyboard.disableRotation();
  map.setMissingStyleImageResolver((id) => {
    const spec = iconSpec(id);
    if (!spec || map.hasImage(id)) return;
    const ratio = Math.max(1, Math.min(3, Math.ceil(window.devicePixelRatio || 1)));
    const data = drawIcon(spec, ratio);
    if (data) map.addImage(id, data, { pixelRatio: ratio });
  });
  return map;
}

export function setMapStyle(map: MapLibreMap, style: StyleSpecification): void {
  map.setStyle(prepareStyle(style), { diff: false });
}

export type { MapLibreMap };
