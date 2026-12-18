import type { IncomingMessage, ServerResponse } from 'node:http';
import { Readable } from 'node:stream';
import type {
  Address,
  AskEvent,
  Division,
  DivisionSubtype,
  EmergencyGroup,
  LibraryHit,
  LibrarySuggestion,
  Place,
  PlaceSummary,
  Problem,
  SearchGroup,
  SearchGroupId,
  ToolName,
} from '../src/api/types';
import { GROUPS } from '../src/map/groups.ts';
import { buildStyle } from '../src/map/style.ts';
import * as ask from './ask.ts';
import {
  BOOKS,
  FILES,
  LIBRARY_DOCUMENTS,
  SOURCES,
  articleHtml,
  articleUrl,
  askInfo,
  fileCollections,
  findArticle,
  iso,
  mapSources,
  mediaInfo,
  photosInfo,
  minimalPdf,
  RELEASE,
  sections,
  status,
  ulid,
  type MockState,
  type StoredDocument,
} from './data.ts';
import { ADDRESSES, CENTER, DIVISIONS, PLACES, REGION_BBOX, hash, overviewLayers, regionLayers, type PlaceFixture } from './geo.ts';
import { writeArchive } from './pmtiles.ts';

type Req = IncomingMessage;
type Res = ServerResponse;

const API = '/api/v1';

export const defaultState = (): MockState => ({ connectivity: 'offline', askAvailable: true, uploadsAllowed: true, mediaAvailable: true, photosReason: null, seaworthy: 'passed' });

class HttpProblem extends Error {
  constructor(
    public status: number,
    public code: string,
    public title: string,
    public extra: Partial<Problem> = {},
    public headers: Record<string, string> = {},
  ) {
    super(title);
  }
}

const invalid = (pointer: string, message: string) =>
  new HttpProblem(422, 'invalid_params', 'Some parameters are not valid', { errors: [{ pointer, message }] });
const notFound = (what = 'Not found') => new HttpProblem(404, 'not_found', what);

function sendJson(res: Res, status: number, body: unknown, headers: Record<string, string> = {}): void {
  const text = JSON.stringify(body);
  res.writeHead(status, {
    'Content-Type': 'application/json; charset=utf-8',
    'Cache-Control': 'no-cache',
    ETag: `W/"${hash(text).toString(16)}"`,
    ...headers,
  });
  res.end(text);
}

function sendProblem(res: Res, p: HttpProblem): void {
  const body: Problem = { type: `urn:snug-harbor:problem:${p.code}`, title: p.title, status: p.status, code: p.code, ...p.extra };
  res.writeHead(p.status, { 'Content-Type': 'application/problem+json', ...p.headers });
  res.end(JSON.stringify(body));
}

async function readBody(req: Req): Promise<string> {
  const parts: Buffer[] = [];
  for await (const chunk of req) parts.push(chunk as Buffer);
  return Buffer.concat(parts).toString('utf8');
}

async function readJson(req: Req): Promise<Record<string, unknown>> {
  const text = await readBody(req);
  if (!text) return {};
  try {
    const value = JSON.parse(text) as unknown;
    if (value && typeof value === 'object' && !Array.isArray(value)) return value as Record<string, unknown>;
  } catch {
    // handled below
  }
  throw new HttpProblem(400, 'bad_request', 'The request body is not valid JSON');
}

function cookies(req: Req): Record<string, string> {
  const out: Record<string, string> = {};
  for (const part of (req.headers.cookie ?? '').split(';')) {
    const [k, ...v] = part.trim().split('=');
    if (k) out[k] = v.join('=');
  }
  return out;
}

// Like the gateway, any response to a request without the cookie sets one.
function giveClientCookie(req: Req, res: Res): void {
  if (cookies(req).harbor_client) return;
  const value = `c${hash(`${Date.now()}${Math.random()}`).toString(36)}${hash(String(Math.random())).toString(36)}`;
  res.setHeader('Set-Cookie', `harbor_client=${value}; Path=/; HttpOnly; SameSite=Strict; Max-Age=31536000`);
}

function clientOf(req: Req): string {
  const id = cookies(req).harbor_client;
  if (id) return id;
  throw new HttpProblem(401, 'client_required', 'This browser needs a Snug Harbor client cookie');
}

function checkOrigin(req: Req): void {
  const origin = req.headers.origin;
  const site = req.headers['sec-fetch-site'];
  if (site === 'same-origin') return;
  if (origin && req.headers.host && new URL(origin).host === req.headers.host) return;
  throw new HttpProblem(403, 'cross_origin', 'Requests that change data must come from the portal');
}

function num(params: URLSearchParams, name: string, opts: { min?: number; max?: number; def?: number; int?: boolean } = {}): number | undefined {
  const raw = params.get(name);
  if (raw === null || raw === '') return opts.def;
  const v = Number(raw);
  if (!Number.isFinite(v) || (opts.int && !Number.isInteger(v))) throw invalid(name, `${name} must be a number`);
  if (opts.min !== undefined && v < opts.min) throw invalid(name, `${name} must be at least ${opts.min}`);
  if (opts.max !== undefined && v > opts.max) throw invalid(name, `${name} must be at most ${opts.max}`);
  return v;
}

function page(params: URLSearchParams) {
  return { limit: num(params, 'limit', { min: 1, max: 100, def: 20, int: true })!, offset: num(params, 'offset', { min: 0, def: 0, int: true })! };
}

function near(params: URLSearchParams): { lat: number; lon: number } | null {
  const lat = num(params, 'lat', { min: -90, max: 90 });
  const lon = num(params, 'lon', { min: -180, max: 180 });
  if ((lat === undefined) !== (lon === undefined)) throw invalid(lat === undefined ? 'lat' : 'lon', 'Send lat and lon together');
  return lat === undefined ? null : { lat, lon: lon! };
}

export function distance(a: { lat: number; lon: number }, b: { lat: number; lon: number }): number {
  const R = 6371008.8;
  const toRad = Math.PI / 180;
  const dLat = (b.lat - a.lat) * toRad;
  const dLon = (b.lon - a.lon) * toRad;
  const h = Math.sin(dLat / 2) ** 2 + Math.cos(a.lat * toRad) * Math.cos(b.lat * toRad) * Math.sin(dLon / 2) ** 2;
  return 2 * R * Math.asin(Math.sqrt(h));
}

export function bearing(a: { lat: number; lon: number }, b: { lat: number; lon: number }): number {
  const toRad = Math.PI / 180;
  const y = Math.sin((b.lon - a.lon) * toRad) * Math.cos(b.lat * toRad);
  const x = Math.cos(a.lat * toRad) * Math.sin(b.lat * toRad) - Math.sin(a.lat * toRad) * Math.cos(b.lat * toRad) * Math.cos((b.lon - a.lon) * toRad);
  return ((Math.atan2(y, x) / toRad) + 360) % 360;
}

function inBox(p: { lat: number; lon: number }, b: readonly number[]): boolean {
  const [w, s, e, n] = b as [number, number, number, number];
  return p.lat >= s && p.lat <= n && (w <= e ? p.lon >= w && p.lon <= e : p.lon >= w || p.lon <= e);
}

function words(q: string): string[] {
  return q
    .toLowerCase()
    .normalize('NFD')
    .replace(/\p{M}/gu, '')
    .split(/[^\p{L}\p{N}]+/u)
    .filter(Boolean);
}

function fold(text: string): string {
  return text.toLowerCase().normalize('NFD').replace(/\p{M}/gu, '');
}

function matches(text: string, q: string): boolean {
  const hay = fold(text);
  return words(q).every((w) => hay.includes(w));
}

const titleCase = (id: string) => id.charAt(0).toUpperCase() + id.slice(1).replace(/_/g, ' ');

// ---------- Library ----------

function pickLanguage(req: Req, params: URLSearchParams): string {
  const langs = new Set(BOOKS.map((b) => b.language));
  const lang = params.get('lang');
  if (lang) return lang;
  for (const part of (req.headers['accept-language'] ?? '').split(',')) {
    const tag = part.split(';')[0]!.trim().split('-')[0]!.toLowerCase();
    if (langs.has(tag)) return tag;
  }
  return langs.has('en') ? 'en' : [...langs][0]!;
}

function snippetFor(body: string[], q: string): { text: string; html: string } {
  const ws = words(q);
  const sentence = body.join(' ').split(/(?<=[.!?])\s+/).find((s) => ws.some((w) => fold(s).includes(w))) ?? body[0]!;
  const esc = sentence.replace(/[&<>]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;' })[c]!).replace(/\[\[|\]\]/g, '');
  const html = ws.reduce((h, w) => h.replace(new RegExp(`(${w.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')})`, 'gi'), '<b>$1</b>'), esc);
  return { text: sentence.replace(/\[\[|\]\]/g, ''), html };
}

function librarySearch(req: Req, params: URLSearchParams, q: string, limit: number, offset: number) {
  const requested = (params.get('books') ?? '').split(',').filter(Boolean);
  if (requested.length > 50) throw invalid('books', 'Search at most 50 books at once');
  let lang = pickLanguage(req, params);
  let searchable = BOOKS.filter((b) => b.full_text_search && b.state !== 'offline');
  if (requested.length) {
    const chosen = requested.map((id) => {
      const b = BOOKS.find((x) => x.id === id);
      if (!b) throw invalid('books', `There's no book ${id}`);
      return b;
    });
    const langs = new Set(chosen.map((b) => b.language));
    if (langs.size > 1) throw invalid('books', 'Books searched together must share a language');
    lang = chosen[0]!.language;
    searchable = searchable.filter((b) => requested.includes(b.id));
  } else {
    searchable = searchable.filter((b) => b.language === lang);
  }
  const hits: (LibraryHit & { score: number })[] = [];
  for (const book of searchable) {
    for (const article of book.articles) {
      const text = `${article.title} ${article.body.join(' ')}`;
      if (!matches(text, q)) continue;
      const s = snippetFor(article.body, q);
      hits.push({
        book_id: book.id,
        book_title: book.title,
        title: article.title,
        url: articleUrl(book, article),
        snippet: s.text,
        snippet_html: s.html,
        word_count: article.body.join(' ').split(/\s+/).length * 40,
        score: matches(article.title, q) ? 2 : 1,
      });
    }
  }
  hits.sort((a, b) => b.score - a.score || a.title.localeCompare(b.title));
  const results = hits.slice(offset, offset + limit).map(({ score: _s, ...h }) => h);
  const otherLanguages = [...new Set(BOOKS.filter((b) => b.full_text_search && b.language !== lang).map((b) => b.language))];
  return {
    q,
    lang,
    books: searchable.map((b) => b.id),
    other_languages: otherLanguages,
    total: hits.length,
    offset,
    results,
    next_offset: offset + limit < hits.length ? offset + limit : null,
  };
}

function librarySuggest(req: Req, params: URLSearchParams) {
  const q = (params.get('q') ?? '').trim();
  if (!q) throw invalid('q', 'Type something to search for');
  const limit = num(params, 'limit', { min: 1, max: 20, def: 8, int: true })!;
  const bookId = params.get('book');
  let books: typeof BOOKS;
  if (bookId) {
    const b = BOOKS.find((x) => x.id === bookId);
    if (!b) throw notFound(`There's no book ${bookId}`);
    books = [b];
  } else {
    const lang = pickLanguage(req, params);
    books = BOOKS.filter((b) => b.language === lang);
  }
  const fq = fold(q);
  const suggestions: LibrarySuggestion[] = [];
  for (const book of books) {
    for (const article of book.articles) {
      const t = fold(article.title);
      if (t.startsWith(fq) || t.includes(` ${fq}`) || (fq.length > 2 && t.includes(fq))) {
        suggestions.push({ kind: 'article', book_id: book.id, book_title: book.title, title: article.title, url: articleUrl(book, article) });
      }
    }
  }
  suggestions.sort((a, b) => Number(fold(b.title).startsWith(fq)) - Number(fold(a.title).startsWith(fq)) || a.title.localeCompare(b.title));
  const out = suggestions.slice(0, Math.max(0, limit - 1));
  const ft = books.find((b) => b.full_text_search);
  if (ft) {
    const lang = ft.language;
    out.push({
      kind: 'full_text',
      book_id: ft.id,
      book_title: bookId ? ft.title : 'All books',
      title: q,
      url: `/#/library?${new URLSearchParams({ q, lang, ...(bookId ? { books: bookId } : {}) })}`,
    });
  }
  return { suggestions: out };
}

// ---------- Places ----------

function addressLine(p: { number?: string; street?: string }): string | null {
  return p.number && p.street ? `${p.number} ${p.street}` : p.street ?? null;
}

function placeSummary(p: PlaceFixture, origin: { lat: number; lon: number } | null): PlaceSummary {
  return {
    id: p.id,
    name: p.name,
    category: p.category,
    category_title: titleCase(p.category),
    group: p.group,
    location: { lat: p.lat, lon: p.lon },
    address_line: addressLine(p),
    confidence: Math.round(p.confidence * 100) / 100,
    distance_m: origin ? Math.round(distance(origin, p)) : null,
    bearing_deg: origin ? Math.round(bearing(origin, p)) : null,
  };
}

function placeDetail(p: PlaceFixture): Place {
  return {
    ...placeSummary(p, null),
    names: { primary: p.name },
    categories: { primary: p.category, alternate: p.alternate },
    address: p.street
      ? { number: p.number ?? null, street: p.street, unit: null, postcode: '05401', locality: 'Burlington', region: 'VT', country: 'US', freeform: null }
      : null,
    phones: p.phone ? [p.phone] : [],
    websites: p.website ? [p.website] : [],
    emails: [],
    brand: null,
    sources: [{ dataset: 'OpenStreetMap', record_id: `n${hash(p.name) % 100000000}` }, { dataset: 'meta', record_id: String(hash(`${p.name}m`)) }],
    release: RELEASE,
    map_url: `/#/maps?place=${p.id}`,
  };
}

function bboxParam(params: URLSearchParams): number[] | null {
  const raw = params.get('bbox');
  if (!raw) return null;
  const parts = raw.split(',').map(Number);
  if (parts.length !== 4 || parts.some((n) => !Number.isFinite(n))) throw invalid('bbox', 'bbox must be west,south,east,north');
  return parts;
}

function groupParam(params: URLSearchParams, required = false): EmergencyGroup | null {
  const g = params.get('group');
  if (!g) {
    if (required) throw invalid('group', 'Choose a group');
    return null;
  }
  if (!(g in GROUPS)) throw invalid('group', `Unknown group ${g}`);
  return g as EmergencyGroup;
}

function searchPlaces(params: URLSearchParams, q: string, origin: { lat: number; lon: number } | null, limit: number, offset: number) {
  const group = groupParam(params);
  const category = params.get('category');
  const bbox = bboxParam(params);
  if (!q && !group && !category) throw invalid('q', 'Send q, group or category');
  let found = PLACES.filter((p) => {
    if (group && p.group !== group) return false;
    if (category && p.category !== category) return false;
    if (bbox && !inBox(p, bbox)) return false;
    if (q) {
      const text = `${p.name} ${p.category} ${titleCase(p.category)} ${p.group ? GROUPS[p.group].title : ''} ${p.street ?? ''}`;
      return matches(text, q);
    }
    return true;
  });
  if (origin) found = found.sort((a, b) => distance(origin, a) - distance(origin, b));
  else if (q) found = found.sort((a, b) => Number(matches(b.name, q)) - Number(matches(a.name, q)));
  return {
    results: found.slice(offset, offset + limit).map((p) => placeSummary(p, origin)),
    total: found.length,
    offset,
    next_offset: offset + limit < found.length ? offset + limit : null,
  };
}

const LOCALITY = { locality: 'Burlington', region: 'VT', country: 'US', postcode: '05401' };

function addressOf(a: (typeof ADDRESSES)[number], origin: { lat: number; lon: number } | null): Address {
  return {
    id: a.id,
    label: `${a.number} ${a.street}, Burlington, VT 05401`,
    number: a.number,
    street: a.street,
    unit: null,
    ...LOCALITY,
    freeform: null,
    location: { lat: Math.round(a.lat * 1e6) / 1e6, lon: Math.round(a.lon * 1e6) / 1e6 },
    distance_m: origin ? Math.round(distance(origin, a)) : null,
  };
}

function searchAddresses(params: URLSearchParams, q: string, origin: { lat: number; lon: number } | null, limit: number, offset: number) {
  const bbox = bboxParam(params);
  const found = ADDRESSES.filter((a) => matches(`${a.number} ${a.street} burlington vt 05401`, q) && (!bbox || inBox(a, bbox)));
  if (origin) found.sort((a, b) => distance(origin, a) - distance(origin, b));
  return {
    results: found.slice(offset, offset + limit).map((a) => addressOf(a, origin)),
    total: found.length,
    offset,
    next_offset: offset + limit < found.length ? offset + limit : null,
  };
}

const SUBTYPE_RANK: DivisionSubtype[] = ['neighborhood', 'locality', 'county', 'region', 'country'];

function divisionOf(d: (typeof DIVISIONS)[number], origin: { lat: number; lon: number } | null): Division {
  const parents: Division['parents'] = [];
  let parent = DIVISIONS.find((x) => x.name === d.parent);
  while (parent) {
    parents.push({ id: parent.id, name: parent.name, subtype: parent.subtype });
    const name = parent.parent;
    parent = DIVISIONS.find((x) => x.name === name);
  }
  return {
    id: d.id,
    name: d.name,
    subtype: d.subtype,
    country: 'US',
    region: d.subtype === 'country' ? null : 'US-VT',
    location: { lat: d.lat, lon: d.lon },
    bbox: d.bbox,
    parents,
    distance_m: origin ? Math.round(distance(origin, d)) : null,
  };
}

function searchDivisions(params: URLSearchParams, q: string, origin: { lat: number; lon: number } | null, limit: number, offset: number) {
  const subtype = params.get('subtype');
  const found = DIVISIONS.filter((d) => matches(d.name, q) && (!subtype || d.subtype === subtype));
  return {
    results: found.slice(offset, offset + limit).map((d) => divisionOf(d, origin)),
    total: found.length,
    offset,
    next_offset: offset + limit < found.length ? offset + limit : null,
  };
}

function documentHits(q: string) {
  return LIBRARY_DOCUMENTS.filter((d) => matches(`${d.title} ${d.text}`, q)).map((d) => {
    const line = d.text.split('\n').find((l) => matches(l, q)) ?? d.text.split('\n')[0]!;
    return { document_id: d.id, title: d.title, page: null, snippet: line.replace(/^#+\s*/, '').slice(0, 200), url: d.url };
  });
}

// ---------- Maps ----------

interface Archives {
  files: Map<string, Uint8Array>;
  sizes: Record<string, number>;
}

let archives: Archives | null = null;

function getArchives(): Archives {
  if (archives) return archives;
  const { overview, region } = mapSources({});
  const files = new Map<string, Uint8Array>();
  const sizes: Record<string, number> = {};
  for (const [theme, layers] of Object.entries(overviewLayers())) {
    const data = writeArchive({ layers, bbox: [-170, 5, -50, 75], minZoom: 0, maxZoom: 6, name: `overview ${theme}`, attribution: 'Overture Maps Foundation' });
    files.set(`/maps/data/${overview.store_id}/${theme}.pmtiles`, data);
    sizes[`overview/${theme}`] = data.length;
  }
  for (const [theme, layers] of Object.entries(regionLayers())) {
    const data = writeArchive({ layers, bbox: REGION_BBOX, minZoom: 0, maxZoom: 14, name: `region ${theme}`, attribution: 'Overture Maps Foundation' });
    files.set(`/maps/data/${region.store_id}/${theme}.pmtiles`, data);
    sizes[`region/${theme}`] = data.length;
  }
  archives = { files, sizes };
  return archives;
}

function mapsInfo() {
  const { overview, region } = mapSources(getArchives().sizes);
  return {
    available: true,
    reason: null,
    styles: [
      { id: 'light', title: 'Light', url: `${API}/maps/styles/light.json`, default: true },
      { id: 'dark', title: 'Dark', url: `${API}/maps/styles/dark.json`, default: false },
    ],
    default_style: 'light',
    overview,
    regions: [region],
    view: { center: CENTER, zoom: 13 },
    bounds: REGION_BBOX,
    attribution: ['© OpenStreetMap contributors', 'Overture Maps Foundation'],
    search: { available: true, reason: null, places: true, addresses: true, divisions: true, release: RELEASE },
    terrain: null,
  };
}

function serveRange(req: Req, res: Res, data: Uint8Array, type: string): void {
  const etag = `"${hash(String(data.length)).toString(16)}"`;
  const range = /^bytes=(\d+)-(\d*)$/.exec(req.headers.range ?? '');
  const common = { 'Content-Type': type, 'Accept-Ranges': 'bytes', ETag: etag, 'Cache-Control': 'no-cache' };
  if (!range) {
    res.writeHead(200, { ...common, 'Content-Length': String(data.length) });
    res.end(Buffer.from(data));
    return;
  }
  const start = Number(range[1]);
  const end = Math.min(range[2] ? Number(range[2]) : data.length - 1, data.length - 1);
  if (start >= data.length || start > end) {
    res.writeHead(416, { 'Content-Range': `bytes */${data.length}` });
    res.end();
    return;
  }
  res.writeHead(206, { ...common, 'Content-Range': `bytes ${start}-${end}/${data.length}`, 'Content-Length': String(end - start + 1) });
  res.end(Buffer.from(data.subarray(start, end + 1)));
}

// ---------- Ask ----------

function writeSse(req: Req, res: Res, answer: NonNullable<ReturnType<typeof ask.getAnswer>>, after: number): void {
  res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', Connection: 'keep-alive', 'X-Accel-Buffering': 'no' });
  res.write(': stream\n\n');
  const terminal = (e: AskEvent) => e.type === 'done' || e.type === 'error';
  const send = (e: { id: number; event: AskEvent }) => res.write(`event: ${e.event.type}\nid: ${e.id}\ndata: ${JSON.stringify(e.event)}\n\n`);
  const finished = answer.events.find((e) => terminal(e.event));
  if (finished) {
    send(finished);
    res.end();
    return;
  }
  for (const e of answer.events) if (e.id > after) send(e);
  const ping = setInterval(() => res.write(': ping\n\n'), 15_000);
  const listener = (e: { id: number; event: AskEvent }) => {
    send(e);
    if (terminal(e.event)) {
      cleanup();
      res.end();
    }
  };
  const cleanup = () => {
    clearInterval(ping);
    answer.listeners.delete(listener);
  };
  answer.listeners.add(listener);
  req.on('close', cleanup);
}

async function uploadDocument(req: Req, session: NonNullable<ReturnType<typeof ask.getSession>>, state: MockState) {
  const info = askInfo(state);
  if (!info.uploads.allowed) throw new HttpProblem(403, 'uploads_disabled', 'Uploads are turned off on this Mac', { reason: 'disabled' });
  if (session.documents.length >= info.uploads.max_files) throw new HttpProblem(409, 'document_limit', 'This conversation has the most documents it can hold');
  const length = Number(req.headers['content-length'] ?? 0);
  if (length > info.uploads.max_bytes + 64_000) throw new HttpProblem(413, 'file_too_large', 'The file is too large');
  const request = new Request(`http://mock${req.url}`, {
    method: 'POST',
    headers: { 'content-type': req.headers['content-type'] ?? '' },
    body: Readable.toWeb(req) as ReadableStream,
    duplex: 'half',
  } as RequestInit);
  let form: FormData;
  try {
    form = await request.formData();
  } catch {
    throw new HttpProblem(400, 'bad_request', 'Send the document as multipart/form-data');
  }
  const file = form.get('file');
  if (!file || typeof file === 'string') throw invalid('file', 'Choose a file to upload');
  if (file.size > info.uploads.max_bytes) throw new HttpProblem(413, 'file_too_large', 'The file is too large');
  const type = file.type || (file.name.endsWith('.md') ? 'text/markdown' : '');
  if (!info.uploads.media_types.includes(type)) throw new HttpProblem(415, 'unsupported_media_type', 'Snug Harbor can read PDF, text and Markdown files');
  const data = new Uint8Array(await file.arrayBuffer());
  const title = String(form.get('title') ?? '').trim() || file.name.replace(/\.[^.]+$/, '');
  const id = ulid('doc', 500 + Math.floor(Math.random() * 100000));
  const doc: StoredDocument = {
    id,
    scope: 'session',
    session_id: session.id,
    title,
    filename: file.name,
    media_type: type,
    bytes: data.length,
    pages: null,
    state: 'processing',
    error: null,
    uploaded_at: iso(),
    url: `${API}/ask/sessions/${session.id}/documents/${id}/content`,
    text: type.startsWith('text/') ? new TextDecoder().decode(data) : title,
    data,
  };
  ask.addDocument(session, doc);
  return ask.publicDocument(doc);
}

// ---------- Router ----------

export interface MockApi {
  handle(req: Req, res: Res, next: () => void): void;
  state: MockState;
}

export function createMockApi(): MockApi {
  const state = defaultState();

  async function route(req: Req, res: Res): Promise<boolean> {
    const url = new URL(req.url ?? '/', 'http://mock');
    const path = url.pathname;
    const params = url.searchParams;
    const method = req.method ?? 'GET';
    const host = req.headers.host ?? 'localhost';

    if (path === '/__mock/state' && method === 'POST') {
      const { reset, ...changes } = await readJson(req);
      if (reset) {
        Object.assign(state, defaultState());
        ask.resetAsk();
      }
      Object.assign(state, changes);
      sendJson(res, 200, state);
      return true;
    }

    if (path.startsWith('/library/content/')) {
      const found = findArticle(path);
      if (!found) {
        const book = BOOKS.find((b) => path === `/library/content/${b.id}/` || path === `/library/content/${b.id}`);
        if (book) {
          res.writeHead(302, { Location: articleUrl(book, book.articles[0]!) });
          res.end();
          return true;
        }
        res.writeHead(404, { 'Content-Type': 'text/html; charset=utf-8' });
        res.end('<!doctype html><title>Not found</title><p>This page is not in the library.</p>');
        return true;
      }
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
      res.end(articleHtml(found.book, found.article));
      return true;
    }

    if (path.startsWith('/maps/data/')) {
      const data = getArchives().files.get(path);
      if (!data) return notFoundPlain(res);
      serveRange(req, res, data, 'application/vnd.pmtiles');
      return true;
    }

    if (path.startsWith('/files/')) {
      const code = SOURCES.find((s) => s.source_code?.archive_url === path)?.source_code;
      if (code) {
        serveRange(req, res, new Uint8Array(code.archive_bytes ?? 0), 'application/x-xz');
        return true;
      }
      const file = FILES.find((f) => f.url === path);
      if (!file) return notFoundPlain(res);
      serveRange(req, res, minimalPdf(file.title), 'application/pdf');
      return true;
    }

    if (!path.startsWith(`${API}/`)) return false;
    const p = path.slice(API.length);

    if (method !== 'GET' && method !== 'HEAD') checkOrigin(req);

    if (p === '/status') return json(res, status(state, host));
    if (p === '/sections') return json(res, { sections: sections(state) });

    if (p === '/library/books') {
      const lang = params.get('lang');
      const category = params.get('category');
      const q = params.get('q');
      const books = BOOKS.filter(
        (b) => (!lang || b.language === lang) && (!category || b.category === category) && (!q || matches(`${b.title} ${b.description}`, q)),
      ).map(({ articles: _a, ...b }) => b);
      const languages = [...new Set(BOOKS.map((b) => b.language))].map((l) => ({ lang: l, count: BOOKS.filter((b) => b.language === l).length }));
      return json(res, { books, languages });
    }
    let m = /^\/library\/books\/([^/]+)$/.exec(p);
    if (m) {
      const book = BOOKS.find((b) => b.id === decodeURIComponent(m![1]!));
      if (!book) throw notFound('There is no such book');
      const { articles: _a, ...b } = book;
      return json(res, b);
    }
    if (p === '/library/search') {
      const q = (params.get('q') ?? '').trim();
      if (!q) throw invalid('q', 'Type something to search for');
      const { limit, offset } = page(params);
      return json(res, librarySearch(req, params, q, limit, offset));
    }
    if (p === '/library/suggest') return json(res, librarySuggest(req, params));

    if (p === '/search') {
      const q = (params.get('q') ?? '').trim();
      if (!q) throw invalid('q', 'Type something to search for');
      const limit = num(params, 'limit', { min: 1, max: 20, def: 5, int: true })!;
      const origin = near(params);
      const all: SearchGroupId[] = ['library', 'places', 'addresses', 'divisions', 'documents'];
      const wanted = (params.get('groups') ?? '').split(',').filter(Boolean) as SearchGroupId[];
      for (const g of wanted) if (!all.includes(g)) throw invalid('groups', `Unknown group ${g}`);
      const groups: SearchGroup[] = [];
      const enc = encodeURIComponent(q);
      for (const g of wanted.length ? wanted : all) {
        if (g === 'library') {
          const r = librarySearch(req, params, q, limit, 0);
          groups.push({ group: 'library', available: true, reason: null, total: r.total, more_url: `/#/library?q=${enc}&lang=${r.lang}`, lang: r.lang, results: r.results });
        } else if (g === 'places') {
          const r = searchPlaces(new URLSearchParams(), q, origin ?? CENTER, limit, 0);
          groups.push({ group: 'places', available: true, reason: null, total: r.total, more_url: `/#/maps?q=${enc}`, results: r.results });
        } else if (g === 'addresses') {
          const r = searchAddresses(new URLSearchParams(), q, origin, limit, 0);
          groups.push({ group: 'addresses', available: true, reason: null, total: r.total, more_url: `/#/maps?q=${enc}`, results: r.results });
        } else if (g === 'divisions') {
          const r = searchDivisions(new URLSearchParams(), q, origin, limit, 0);
          groups.push({ group: 'divisions', available: true, reason: null, total: r.total, more_url: `/#/maps?q=${enc}`, results: r.results });
        } else {
          const hits = documentHits(q);
          groups.push({ group: 'documents', available: true, reason: null, total: hits.length, more_url: `/#/files?q=${enc}`, results: hits.slice(0, limit) });
        }
      }
      return json(res, { q, groups });
    }

    if (p === '/maps') return json(res, mapsInfo());
    m = /^\/maps\/styles\/([a-z0-9-]+)\.json$/.exec(p);
    if (m) {
      const theme = m[1];
      if (theme !== 'light' && theme !== 'dark') throw notFound('There is no such style');
      const info = mapsInfo();
      const origin = `http://${host}`;
      return json(res, buildStyle({ overview: info.overview, regions: info.regions, theme, resolveUrl: (u) => `${origin}${u}`, name: `Snug Harbor ${theme}` }));
    }
    if (p === '/places/search') {
      const { limit, offset } = page(params);
      return json(res, searchPlaces(params, (params.get('q') ?? '').trim(), near(params), limit, offset));
    }
    if (p === '/places/nearest') {
      const origin = near(params);
      if (!origin) throw invalid('lat', 'Send lat and lon');
      const group = groupParam(params, true)!;
      const radius = num(params, 'radius_m', { min: 1, max: 100_000, def: 10_000, int: true })!;
      const limit = num(params, 'limit', { min: 1, max: 50, def: 5, int: true })!;
      const found = PLACES.filter((x) => x.group === group && distance(origin, x) <= radius).sort((a, b) => distance(origin, a) - distance(origin, b));
      return json(res, { group, origin, radius_m: radius, in_coverage: inBox(origin, REGION_BBOX), results: found.slice(0, limit).map((x) => placeSummary(x, origin)) });
    }
    if (p === '/places/categories') {
      const groups = (Object.keys(GROUPS) as EmergencyGroup[]).map((g) => ({ id: g, title: GROUPS[g].title, count: PLACES.filter((x) => x.group === g).length }));
      const cats = [...new Set(PLACES.map((x) => x.category))].sort().map((c) => ({
        id: c,
        title: titleCase(c),
        group: PLACES.find((x) => x.category === c)!.group,
        count: PLACES.filter((x) => x.category === c).length,
      }));
      return json(res, { groups, categories: cats });
    }
    m = /^\/places\/([^/]+)$/.exec(p);
    if (m) {
      const place = PLACES.find((x) => x.id === decodeURIComponent(m![1]!));
      if (!place) throw notFound('There is no such place in your maps');
      return json(res, placeDetail(place));
    }
    if (p === '/addresses/search') {
      const q = (params.get('q') ?? '').trim();
      if (!q) throw invalid('q', 'Type an address');
      const { limit, offset } = page(params);
      return json(res, searchAddresses(params, q, near(params), limit, offset));
    }
    if (p === '/reverse') {
      const origin = near(params);
      if (!origin) throw invalid('lat', 'Send lat and lon');
      const radius = num(params, 'radius_m', { min: 1, max: 1000, def: 100, int: true })!;
      const closest = [...ADDRESSES].sort((a, b) => distance(origin, a) - distance(origin, b))[0];
      const address = closest && distance(origin, closest) <= radius ? addressOf(closest, origin) : null;
      const divisions = DIVISIONS.filter((d) => inBox(origin, d.bbox))
        .sort((a, b) => SUBTYPE_RANK.indexOf(a.subtype) - SUBTYPE_RANK.indexOf(b.subtype))
        .map((d) => divisionOf(d, null));
      return json(res, { location: origin, in_coverage: inBox(origin, REGION_BBOX), address, divisions });
    }
    if (p === '/divisions/search') {
      const q = (params.get('q') ?? '').trim();
      if (!q) throw invalid('q', 'Type a place name');
      const { limit, offset } = page(params);
      return json(res, searchDivisions(params, q, near(params), limit, offset));
    }

    if (p === '/ask') {
      const info = askInfo(state);
      info.queue.depth = ask.queueDepth();
      return json(res, info);
    }
    if (p.startsWith('/ask/')) return askRoute(req, res, p, params, method);

    if (p === '/documents') {
      const q = (params.get('q') ?? '').trim();
      const docs = LIBRARY_DOCUMENTS.filter((d) => !q || matches(`${d.title} ${d.text}`, q)).map(ask.publicDocument);
      return json(res, { documents: docs });
    }
    m = /^\/documents\/([^/]+)(\/content)?$/.exec(p);
    if (m) {
      const doc = LIBRARY_DOCUMENTS.find((d) => d.id === m![1]);
      if (!doc) throw notFound('There is no such document');
      if (m[2]) return sendBytes(res, doc);
      return json(res, ask.publicDocument(doc));
    }
    if (p === '/files') {
      const { limit, offset } = page(params);
      const q = (params.get('q') ?? '').trim();
      const found = FILES.filter(
        (f) =>
          (!params.get('store_id') || f.store_id === params.get('store_id')) &&
          (!params.get('category') || f.category === params.get('category')) &&
          (!q || matches(`${f.title} ${f.filename} ${(f.tags ?? []).join(' ')}`, q)),
      );
      return json(res, {
        collections: fileCollections(),
        files: found.slice(offset, offset + limit),
        total: found.length,
        offset,
        next_offset: offset + limit < found.length ? offset + limit : null,
      });
    }
    if (p === '/sources') return json(res, { sources: SOURCES });
    if (p === '/media') {
      if (!state.mediaAvailable) {
        throw new HttpProblem(503, 'section_unavailable', 'Media is not available right now', { section: 'media', reason: 'service_down' });
      }
      return json(res, mediaInfo(host));
    }
    if (p === '/photos') {
      if (state.photosReason) {
        throw new HttpProblem(503, 'section_unavailable', 'Photos is not available right now', { section: 'photos', reason: state.photosReason });
      }
      return json(res, photosInfo(host));
    }
    if (['/learn', '/apps', '/tools'].includes(p)) {
      throw new HttpProblem(501, 'not_implemented', 'This arrives in a later version');
    }
    throw notFound();
  }

  async function askRoute(req: Req, res: Res, p: string, params: URLSearchParams, method: string): Promise<boolean> {
    const client = clientOf(req);
    if (p === '/ask/sessions' && method === 'GET') {
      const { limit, offset } = page(params);
      return json(res, ask.listSessions(client, limit, offset));
    }
    if (p === '/ask/sessions' && method === 'POST') {
      const body = await readJson(req);
      if (body.title !== undefined && (typeof body.title !== 'string' || body.title.length > 200)) throw invalid('/title', 'Use a title of up to 200 characters');
      const s = ask.createSession(client, body.title as string | undefined);
      return json(res, ask.sessionView(s), 201, { Location: `${API}/ask/sessions/${s.id}` });
    }
    const m = /^\/ask\/sessions\/([^/]+)(\/.*)?$/.exec(p);
    if (!m) throw notFound();
    const session = ask.getSession(client, m[1]!);
    if (!session) throw notFound('There is no such conversation');
    const rest = m[2] ?? '';

    if (!rest) {
      if (method === 'GET') return json(res, ask.sessionView(session));
      if (method === 'PATCH') {
        const body = await readJson(req);
        const title = typeof body.title === 'string' ? body.title.trim() : '';
        if (!title || title.length > 200) throw invalid('/title', 'Use a title of 1 to 200 characters');
        session.title = title;
        session.updated_at = iso();
        return json(res, ask.sessionView(session));
      }
      if (method === 'DELETE') {
        ask.deleteSession(session);
        res.writeHead(204).end();
        return true;
      }
    }
    if (rest === '/messages' && method === 'POST') {
      if (!state.askAvailable) throw new HttpProblem(503, 'section_unavailable', 'Ask is not available right now', { section: 'ask', reason: 'service_down' });
      if (session.answering) throw new HttpProblem(409, 'session_busy', 'This conversation is still answering');
      const body = await readJson(req);
      const content = typeof body.content === 'string' ? body.content.trim() : '';
      if (!content) throw invalid('/content', 'Type a question');
      if (content.length > 8000) throw invalid('/content', 'Questions can be up to 8,000 characters');
      if (ask.queueDepth() >= askInfo(state).queue.max) throw new HttpProblem(503, 'queue_full', 'Too many questions are waiting', {}, { 'Retry-After': '20' });
      const tools = Array.isArray(body.tools) ? (body.tools as ToolName[]) : undefined;
      const { answer } = ask.startAnswer(session, content, body.think !== false, tools);
      writeSse(req, res, answer, 0);
      return true;
    }
    const em = /^\/messages\/([^/]+)\/events$/.exec(rest);
    if (em && method === 'GET') {
      const answer = ask.getAnswer(session, em[1]!);
      if (!answer) throw notFound('There is no such answer');
      const last = Number(req.headers['last-event-id'] ?? 0) || 0;
      writeSse(req, res, answer, last);
      return true;
    }
    if (rest === '/stop' && method === 'POST') {
      if (session.answering) session.answering.stop = true;
      res.writeHead(204).end();
      return true;
    }
    if (rest === '/documents' && method === 'GET') return json(res, { documents: session.documents.map(ask.publicDocument) });
    if (rest === '/documents' && method === 'POST') {
      const doc = await uploadDocument(req, session, state);
      return json(res, doc, 201);
    }
    const dm = /^\/documents\/([^/]+)(\/content)?$/.exec(rest);
    if (dm) {
      const doc = session.documents.find((d) => d.id === dm[1]);
      if (!doc) throw notFound('There is no such document');
      if (dm[2] && method === 'GET') return sendBytes(res, doc);
      if (method === 'GET') return json(res, ask.publicDocument(doc));
      if (method === 'DELETE') {
        session.documents = session.documents.filter((d) => d !== doc);
        res.writeHead(204).end();
        return true;
      }
    }
    throw new HttpProblem(405, 'bad_request', 'Method not allowed');
  }

  return {
    state,
    handle(req, res, next) {
      giveClientCookie(req, res);
      route(req, res)
        .then((handled) => {
          if (!handled) next();
        })
        .catch((err: unknown) => {
          if (err instanceof HttpProblem) return sendProblem(res, err);
          console.error('[mock]', err);
          sendProblem(res, new HttpProblem(500, 'internal', 'The mock failed', { detail: String(err) }));
        });
    },
  };
}

function json(res: Res, body: unknown, status = 200, headers: Record<string, string> = {}): true {
  sendJson(res, status, body, headers);
  return true;
}

function notFoundPlain(res: Res): true {
  res.writeHead(404, { 'Content-Type': 'text/plain' });
  res.end('Not found');
  return true;
}

function sendBytes(res: Res, doc: StoredDocument): true {
  res.writeHead(200, { 'Content-Type': doc.media_type, 'Content-Disposition': `inline; filename="${doc.filename}"` });
  res.end(Buffer.from(doc.data));
  return true;
}
