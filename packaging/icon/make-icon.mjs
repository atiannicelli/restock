// Draws Snug Harbor's icon (a small desktop computer with an Americas-facing globe on top) and writes:
//   packaging/icon/AppIcon.svg          the 1024 px master
//   packaging/macos/AppIcon.iconset/    PNGs for iconutil, rendered by Chromium
//   portal/public/favicon.svg           the portal's favicon
// Continents are Natural Earth land polygons (public domain), fetched from a pinned release and checked by hash.
// Usage: npm ci && npx playwright-core install chromium-headless-shell && npm run build
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import * as d3 from 'd3-geo';
import { chromium } from 'playwright-core';

const here = new URL('./', import.meta.url);
const root = new URL('../../', import.meta.url);

const NATURAL_EARTH = 'https://raw.githubusercontent.com/nvkelso/natural-earth-vector/v5.1.2/geojson/';
const LAND = {
  '110m': { file: 'ne_110m_land.geojson', sha256: '9e0729ee253ca7d7a5c4ae9395fb1902264c5377c52e224d13dd85010e2835d9' },
  '50m': { file: 'ne_50m_land.geojson', sha256: 'e874b27a51d146452be360cafb3cc50c86001074a67d534113e6534682f9826b' },
};

async function land(scale, minArea = 0) {
  const { file, sha256 } = LAND[scale];
  const cache = new URL(`.cache/${file}`, here);
  if (!fs.existsSync(cache)) {
    const res = await fetch(NATURAL_EARTH + file);
    if (!res.ok) throw new Error(`${file}: HTTP ${res.status}`);
    fs.mkdirSync(new URL('.cache/', here), { recursive: true });
    fs.writeFileSync(cache, Buffer.from(await res.arrayBuffer()));
  }
  const data = fs.readFileSync(cache);
  const got = createHash('sha256').update(data).digest('hex');
  if (got !== sha256) throw new Error(`${file}: sha256 ${got}, expected ${sha256}`);
  // d3-geo wants clockwise exterior rings; drop islands too small to see.
  const polygons = JSON.parse(data).features
    .flatMap((f) => (f.geometry.type === 'Polygon' ? [f.geometry.coordinates] : f.geometry.coordinates))
    .map((rings) => {
      if (d3.geoArea({ type: 'Polygon', coordinates: rings }) > 2 * Math.PI) rings.forEach((r) => r.reverse());
      return rings;
    })
    .filter((rings) => d3.geoArea({ type: 'Polygon', coordinates: rings }) >= minArea);
  return { type: 'MultiPolygon', coordinates: polygons };
}

const f1 = (n) => +n.toFixed(1);
const poly = (pts) => 'M' + pts.map((p) => `${f1(p[0])} ${f1(p[1])}`).join('L') + 'Z';
const line = (pts) => 'M' + pts.map((p) => `${f1(p[0])} ${f1(p[1])}`).join('L');

function hull(points) {
  const p = points.slice().sort((a, b) => a[0] - b[0] || a[1] - b[1]);
  const cross = (o, a, b) => (a[0] - o[0]) * (b[1] - o[1]) - (a[1] - o[1]) * (b[0] - o[0]);
  const half = (pts) => {
    const out = [];
    for (const q of pts) {
      while (out.length >= 2 && cross(out.at(-2), out.at(-1), q) <= 0) out.pop();
      out.push(q);
    }
    return out.slice(0, -1);
  };
  return half(p).concat(half(p.reverse()));
}
const area = (q) => q.reduce((s, p, i) => { const n = q[(i + 1) % q.length]; return s + p[0] * n[1] - n[0] * p[1]; }, 0) / 2;

// World space: x right, y up, z toward the viewer. The camera looks down at `elev` degrees with mild perspective.
function camera({ elev, D, scale }) {
  const ce = Math.cos((elev * Math.PI) / 180), se = Math.sin((elev * Math.PI) / 180);
  const view = ([x, y, z]) => [x, y * ce - z * se, z * ce + y * se];
  const project = (p) => { const [x, y, z] = view(p); const s = D / (D - z); return [x * s * scale, -y * s * scale]; };
  const radiusAt = (p, r) => r * scale * (D / (D - view(p)[2]));
  return { project, radiusAt, scale };
}

// A rounded-square footprint, sampled with outward normals.
function footprint(S, rc, N = 240) {
  const a = S / 2 - rc, pts = [];
  for (let k = 0; k < N; k++) {
    const t = ((k + 0.5) * 2 * Math.PI) / N, c = Math.cos(t), s = Math.sin(t);
    pts.push({ x: Math.sign(c) * a + rc * c, z: Math.sign(s) * a + rc * s, nx: c, nz: s });
  }
  return pts;
}

const hex = (h) => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16));
const mix = (a, b, t) => '#' + hex(a).map((v, i) => Math.round(v + (hex(b)[i] - v) * t).toString(16).padStart(2, '0')).join('');

const NIGHT = {
  cam: { elev: 15, D: 5, scale: 520 },
  box: { S: 1, rc: 0.17, H: 0.23, foot: 0.035 },
  R: 0.43, nudge: 14, rotate: [82, -14, 0], graticule: 30,
  c: {
    wallLight: '#7b838b', wallDark: '#23282d', ambient: 0.45, wallShade: 0.3, topBack: '#6b737b', topFront: '#3d444b',
    foot: '#0f1214', floorShadow: 0.55, bevel: 0.45, led: '#8affc8',
    ocean: ['#6fe0d8', '#1f97a0', '#0f5d6c', '#08313d'], sphereShade: 0.55, land: '#f4edd6', landEdge: '#c9bf9f',
    gratOpacity: 0.2, specular: 0.35, rim: '#b8fff4',
  },
};

function box(cam, { S, rc, H, foot }, c, N) {
  const fp = footprint(S, rc, N);
  const top = fp.map((p) => cam.project([p.x, H, p.z]));
  const bot = fp.map((p) => cam.project([p.x, foot, p.z]));
  const front = fp.reduce((best, p, i) => (p.nz > fp[best].nz ? i : best), 0);
  const n = fp.length;
  const frontSign = Math.sign(area([top[front], top[(front + 1) % n], bot[(front + 1) % n], bot[front]]));
  // The camera has no yaw, so each visible wall strip owns its own x range: shade the walls with one
  // horizontal gradient whose stops follow Lambert lighting from the upper left.
  const shades = [];
  for (let i = 0; i < n; i++) {
    const j = (i + 1) % n, q = [top[i], top[j], bot[j], bot[i]];
    if (Math.sign(area(q)) !== frontSign || Math.abs(area(q)) < 1e-6) continue;
    const nx = fp[i].nx + fp[j].nx, nz = fp[i].nz + fp[j].nz, len = Math.hypot(nx, nz);
    const lit = Math.max(0, (nx / len) * -0.35 + (nz / len) * 0.94);
    shades.push({ x: (top[i][0] + top[j][0]) / 2, col: mix(c.wallDark, c.wallLight, c.ambient + (1 - c.ambient) * lit) });
  }
  shades.sort((p, q) => p.x - q.x);
  const x0 = Math.min(...top.map((p) => p[0])), x1 = Math.max(...top.map((p) => p[0]));
  const walls = shades.filter((s, i) => i === 0 || i === shades.length - 1 || s.col !== shades[i - 1].col)
    .map((s) => `<stop offset="${((s.x - x0) / (x1 - x0)).toFixed(3)}" stop-color="${s.col}"/>`);
  const edge = fp.map((p, i) => ({ q: top[i], t: Math.atan2(p.nz, p.nx) }))
    .filter((e) => e.t > -0.2 && e.t < Math.PI + 0.2).sort((a, b) => a.t - b.t).map((e) => e.q);
  const ys = (pts) => pts.map((p) => p[1]);
  return {
    top, walls, x0, x1, edge, H,
    body: hull(top.concat(bot)),
    feet: hull(footprint(S * 0.9, rc * 0.9, N).flatMap((p) => [cam.project([p.x, 0, p.z]), cam.project([p.x, foot + 0.01, p.z])])),
    led: cam.project([S / 2 - rc - 0.04, foot + (H - foot) * 0.48, S / 2 + 0.002]),
    floor: (k) => poly(hull(footprint(S * k, rc * k, N).map((p) => cam.project([p.x, 0, p.z + 0.02])))),
    topMin: Math.min(...ys(top)), topMax: Math.max(...ys(top)), botMax: Math.max(...ys(bot)),
  };
}

function icon(v, landShapes, { digits = 1, samples = 160, precision = 0.3, favicon = false } = {}) {
  const cam = camera(v.cam), c = v.c;
  const b = box(cam, v.box, c, samples);
  const gC = cam.project([0, b.H + v.R * 0.985, 0]);
  const gR = cam.radiusAt([0, b.H + v.R, 0], v.R);
  // Centre the stack (globe top to box bottom) on the tile, nudged down for the floor shadow.
  const ty = 512 + v.nudge - (gC[1] - gR + b.botMax + 0.03 * cam.scale) / 2;
  const proj = d3.geoOrthographic().rotate(v.rotate).scale(gR).translate(gC).clipAngle(90).precision(precision);
  const path = d3.geoPath(proj).digits(digits);
  const contact = poly(footprint(v.R * 1.25, v.R * 0.62, samples / 2).map((p) => cam.project([p.x, b.H, p.z])));
  const ledR = 0.012 * cam.scale;
  const [gx, gy] = gC.map(f1), r = f1(gR);
  const sx = f1(gC[0] - gR * 0.36), sy = f1(gC[1] - gR * 0.42);
  const R = 824 * 0.225;
  // The favicon drops the macOS icon grid's margin and the tile's drop shadow.
  const viewBox = favicon ? '96 96 832 832' : '0 0 1024 1024';
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="${viewBox}" width="${favicon ? 32 : 1024}" height="${favicon ? 32 : 1024}">
<defs>
<linearGradient id="tile" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#218c6b"/><stop offset="1" stop-color="#0d544a"/></linearGradient>
<radialGradient id="glow" cx="0.5" cy="0.12" r="0.75"><stop offset="0" stop-color="#fff" stop-opacity="0.16"/><stop offset="1" stop-color="#fff" stop-opacity="0"/></radialGradient>
<filter id="tileShadow" x="-10%" y="-10%" width="120%" height="125%"><feDropShadow dx="0" dy="10" stdDeviation="10" flood-color="#000" flood-opacity="0.3"/></filter>
<linearGradient id="topFace" gradientUnits="userSpaceOnUse" x1="0" y1="${f1(b.topMin)}" x2="0" y2="${f1(b.topMax)}"><stop offset="0" stop-color="${c.topBack}"/><stop offset="1" stop-color="${c.topFront}"/></linearGradient>
<linearGradient id="walls" gradientUnits="userSpaceOnUse" x1="${f1(b.x0)}" y1="0" x2="${f1(b.x1)}" y2="0">${b.walls.join('')}</linearGradient>
<linearGradient id="wallShade" gradientUnits="userSpaceOnUse" x1="0" y1="${f1(b.topMax - 0.02 * cam.scale)}" x2="0" y2="${f1(b.botMax)}"><stop offset="0" stop-color="#000" stop-opacity="0"/><stop offset="1" stop-color="#000" stop-opacity="${c.wallShade}"/></linearGradient>
<radialGradient id="ocean" cx="0.36" cy="0.3" r="0.78"><stop offset="0" stop-color="${c.ocean[0]}"/><stop offset="0.45" stop-color="${c.ocean[1]}"/><stop offset="0.85" stop-color="${c.ocean[2]}"/><stop offset="1" stop-color="${c.ocean[3]}"/></radialGradient>
<radialGradient id="sphereShade" cx="0.34" cy="0.28" r="0.82"><stop offset="0.55" stop-color="#001020" stop-opacity="0"/><stop offset="1" stop-color="#001020" stop-opacity="${c.sphereShade}"/></radialGradient>
<radialGradient id="ledGlow"><stop offset="0" stop-color="${c.led}" stop-opacity="0.9"/><stop offset="1" stop-color="${c.led}" stop-opacity="0"/></radialGradient>
<clipPath id="globeClip"><circle cx="${gx}" cy="${gy}" r="${r}"/></clipPath>
<clipPath id="topClip"><path d="${poly(b.top)}"/></clipPath>
<filter id="blurL" x="-30%" y="-60%" width="160%" height="220%"><feGaussianBlur stdDeviation="${f1(0.028 * cam.scale)}"/></filter>
<filter id="blurM" x="-30%" y="-60%" width="160%" height="220%"><feGaussianBlur stdDeviation="${f1(0.012 * cam.scale)}"/></filter>
<filter id="blurS" x="-30%" y="-60%" width="160%" height="220%"><feGaussianBlur stdDeviation="${f1(0.005 * cam.scale)}"/></filter>
<filter id="spec" x="-50%" y="-50%" width="200%" height="200%"><feGaussianBlur stdDeviation="${f1(gR * 0.09)}"/></filter>
</defs>
<rect x="100" y="100" width="824" height="824" rx="${f1(R)}" fill="url(#tile)"${favicon ? '' : ' filter="url(#tileShadow)"'}/>
<rect x="100" y="100" width="824" height="824" rx="${f1(R)}" fill="url(#glow)"/>
<rect x="101.5" y="101.5" width="821" height="821" rx="${f1(R - 1.5)}" fill="none" stroke="#fff" stroke-opacity="0.14" stroke-width="3"/>
<g transform="translate(512 ${f1(ty)})">
<path d="${b.floor(1.06)}" opacity="${c.floorShadow}" filter="url(#blurL)"/>
<path d="${b.floor(0.98)}" opacity="0.45" filter="url(#blurM)"/>
<path d="${poly(b.feet)}" fill="${c.foot}"/>
<path d="${poly(b.body)}" fill="url(#walls)"/>
<path d="${poly(b.body)}" fill="url(#wallShade)"/>
<path d="${poly(b.top)}" fill="url(#topFace)"/>
<path d="${line(b.edge)}" fill="none" stroke="#fff" stroke-opacity="${c.bevel}" stroke-width="${f1(0.006 * cam.scale)}" stroke-linecap="round"/>
<circle cx="${f1(b.led[0])}" cy="${f1(b.led[1])}" r="${f1(ledR * 3)}" fill="url(#ledGlow)"/><circle cx="${f1(b.led[0])}" cy="${f1(b.led[1])}" r="${f1(ledR)}" fill="${c.led}"/>
<g clip-path="url(#topClip)"><path d="${contact}" opacity="0.3" filter="url(#blurM)"/></g>
<circle cx="${gx}" cy="${f1(gC[1] + gR * 0.04)}" r="${r}" opacity="0.18" filter="url(#blurS)"/>
<g clip-path="url(#globeClip)">
<circle cx="${gx}" cy="${gy}" r="${r}" fill="url(#ocean)"/>
<path d="${path(d3.geoGraticule().step([v.graticule, v.graticule])())}" fill="none" stroke="#fff" stroke-opacity="${c.gratOpacity}" stroke-width="${f1(gR * 0.012)}"/>
<path d="${path(landShapes)}" fill="${c.land}" stroke="${c.landEdge}" stroke-width="${f1(gR * 0.008)}" stroke-linejoin="round"/>
<circle cx="${gx}" cy="${gy}" r="${r}" fill="url(#sphereShade)"/>
<ellipse cx="${sx}" cy="${sy}" rx="${f1(gR * 0.32)}" ry="${f1(gR * 0.2)}" transform="rotate(-35 ${sx} ${sy})" fill="#fff" opacity="${c.specular}" filter="url(#spec)"/>
</g>
<circle cx="${gx}" cy="${gy}" r="${f1(gR * 0.988)}" fill="none" stroke="${c.rim}" stroke-opacity="0.55" stroke-width="${f1(gR * 0.024)}"/>
</g>
</svg>
`;
}

const write = (rel, text) => {
  fs.writeFileSync(new URL(rel, root), text);
  console.log(`${rel}: ${(Buffer.byteLength(text) / 1024).toFixed(1)} KB`);
};

const master = icon(NIGHT, await land('110m', 1e-4));
write('packaging/icon/AppIcon.svg', master);
write('portal/public/favicon.svg', icon(NIGHT, await land('110m', 1e-3), { digits: 0, samples: 48, precision: 2, favicon: true }));

const iconset = new URL('packaging/macos/AppIcon.iconset/', root);
fs.rmSync(iconset, { recursive: true, force: true });
fs.mkdirSync(iconset, { recursive: true });
const browser = await chromium.launch();
const page = await browser.newPage({ deviceScaleFactor: 1 });
const src = `data:image/svg+xml;base64,${Buffer.from(master).toString('base64')}`;
for (const points of [16, 32, 128, 256, 512]) {
  for (const [scale, suffix] of [[1, ''], [2, '@2x']]) {
    const px = points * scale;
    await page.setViewportSize({ width: Math.max(px, 64), height: Math.max(px, 64) });
    await page.setContent(`<body style="margin:0"><img width="${px}" height="${px}" src="${src}"></body>`);
    await page.waitForFunction(() => document.images[0].complete);
    await page.screenshot({
      path: new URL(`icon_${points}x${points}${suffix}.png`, iconset).pathname,
      clip: { x: 0, y: 0, width: px, height: px }, omitBackground: true,
    });
  }
}
await browser.close();
console.log('packaging/macos/AppIcon.iconset: 10 PNGs');
