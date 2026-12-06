import makiPaths from 'virtual:maki-icons';
import type { EmergencyGroup } from '../api/types';
import { GROUPS } from './groups';

export const ICON_PREFIX = 'restock-';

export interface IconSpec {
  path: string;
  color: string;
  /** `badge` is a white glyph on a coloured disc; `pin` is a map pin for results. */
  shape: 'badge' | 'pin';
}

export function iconSpec(name: string): IconSpec | null {
  if (!name.startsWith(ICON_PREFIX)) return null;
  const key = name.slice(ICON_PREFIX.length);
  if (key === 'pin' || key === 'pin-selected') {
    return { path: makiPaths.marker ?? '', color: key === 'pin' ? '#1b5e20' : '#c2185b', shape: 'pin' };
  }
  const group = GROUPS[key as EmergencyGroup];
  if (!group) return null;
  return { path: makiPaths[group.icon] ?? '', color: group.color, shape: 'badge' };
}

/** Draws an icon for `map.addImage`. Returns null where canvas isn't available. */
export function drawIcon(spec: IconSpec, pixelRatio: number): ImageData | null {
  const css = spec.shape === 'pin' ? 30 : 22;
  const size = Math.round(css * pixelRatio);
  const canvas = document.createElement('canvas');
  canvas.width = size;
  canvas.height = size;
  const ctx = canvas.getContext('2d');
  if (!ctx || typeof Path2D === 'undefined') return null;
  ctx.scale(pixelRatio, pixelRatio);
  const glyph = new Path2D(spec.path);
  if (spec.shape === 'badge') {
    ctx.beginPath();
    ctx.arc(11, 11, 10, 0, Math.PI * 2);
    ctx.fillStyle = spec.color;
    ctx.fill();
    ctx.lineWidth = 1.5;
    ctx.strokeStyle = '#ffffff';
    ctx.stroke();
    ctx.translate(3.5, 3.5);
    ctx.fillStyle = '#ffffff';
    ctx.fill(glyph);
  } else {
    ctx.translate(1, 0);
    ctx.scale(28 / 15, 28 / 15);
    ctx.lineWidth = 1.2;
    ctx.strokeStyle = '#ffffff';
    ctx.lineJoin = 'round';
    ctx.stroke(glyph);
    ctx.fillStyle = spec.color;
    ctx.fill(glyph);
  }
  return ctx.getImageData(0, 0, size, size);
}

/** An inline SVG of a group's icon for lists, matching the map. */
export function GroupIcon({ group, size = 22 }: { group: EmergencyGroup | null | undefined; size?: number }) {
  const info = group ? GROUPS[group] : null;
  const path = makiPaths[info?.icon ?? 'marker'] ?? '';
  return (
    <svg class="group-icon" width={size} height={size} viewBox="0 0 22 22" aria-hidden="true" focusable="false">
      <circle cx="11" cy="11" r="10" fill={info?.color ?? '#6b6b6b'} stroke="#fff" stroke-width="1.5" />
      <path d={path} fill="#fff" transform="translate(3.5 3.5)" />
    </svg>
  );
}
