// @vitest-environment node
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { bundle, createConfig } from '@redocly/openapi-core';
import Ajv2020 from 'ajv/dist/2020.js';
import addFormats from 'ajv-formats';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import { readAskEvents } from '../src/api/sse';
import { createMockApi } from '../mock/api';

// The portal is developed against the mock, so the mock must answer exactly as the contract says restockd will.

const CONTRACT = resolve(dirname(fileURLToPath(import.meta.url)), '../../api/portal.openapi.yaml');

type Doc = { paths: Record<string, Record<string, { responses: Record<string, unknown> }>> };

let server: Server;
let base = '';
let doc: Doc;
let ajv: InstanceType<typeof Ajv2020>;
let cookie = '';

function pointer(...parts: string[]): string {
  return parts.map((p) => p.replace(/~/g, '~0').replace(/\//g, '~1')).join('/');
}

function check(path: string, method: string, status: string, body: unknown, media = 'application/json'): void {
  const ref = `contract#/${pointer('paths', path, method, 'responses', status, 'content', media, 'schema')}`;
  const validate = ajv.getSchema(ref) ?? ajv.compile({ $ref: ref });
  const ok = validate(body);
  expect(ok, `${method.toUpperCase()} ${path} ${status}: ${ajv.errorsText(validate.errors, { separator: '\n' })}`).toBe(true);
}

async function call(url: string, init: RequestInit = {}): Promise<Response> {
  const headers = new Headers(init.headers);
  headers.set('Origin', base);
  if (cookie) headers.set('Cookie', cookie);
  let res = await fetch(`${base}${url}`, { ...init, headers });
  const set = res.headers.get('set-cookie');
  if (set) {
    cookie = set.split(';')[0]!;
    if (res.status === 401) {
      headers.set('Cookie', cookie);
      res = await fetch(`${base}${url}`, { ...init, headers });
    }
  }
  return res;
}

async function get(template: string, url: string = template): Promise<any> {
  const res = await call(`/api/v1${url}`);
  expect(res.status, url).toBe(200);
  const body = await res.json();
  check(template, 'get', '200', body);
  return body;
}

beforeAll(async () => {
  const config = await createConfig({});
  const { bundle: result } = await bundle({ ref: CONTRACT, config, dereference: false });
  doc = result.parsed as Doc;
  ajv = new Ajv2020({ strict: false, allErrors: true });
  addFormats(ajv);
  ajv.addSchema(doc as object, 'contract');

  const mock = createMockApi();
  server = createServer((req, res) =>
    mock.handle(req, res, () => {
      res.statusCode = 404;
      res.end();
    }),
  );
  await new Promise<void>((done) => server.listen(0, '127.0.0.1', done));
  base = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
}, 30_000);

afterAll(() => new Promise<void>((done) => server.close(() => done())));

describe('mock API matches the contract', () => {
  it('answers status, sections and the catalogue pages', async () => {
    for (const path of ['/status', '/sections', '/sources', '/files', '/documents', '/media', '/photos']) await get(path);
  });

  it('answers phase 2 sections as not implemented', async () => {
    for (const path of ['/learn', '/apps', '/tools']) {
      const res = await call(`/api/v1${path}`);
      expect(res.status, path).toBe(501);
      expect(doc.paths[path]!.get!.responses['501'], path).toBeDefined();
      const body = await res.json();
      const validate = ajv.getSchema('contract#/components/schemas/Problem')!;
      expect(validate(body), ajv.errorsText(validate.errors)).toBe(true);
      expect(body.code).toBe('not_implemented');
    }
  });

  it('answers library endpoints', async () => {
    const books = await get('/library/books');
    expect(books.books.length).toBeGreaterThan(0);
    await get('/library/books/{book_id}', `/library/books/${books.books[0].id}`);
    const found = await get('/library/search', '/library/search?q=water');
    expect(found.results.length).toBeGreaterThan(0);
    await get('/library/suggest', '/library/suggest?q=hypo');
    await get('/search', '/search?q=hospital');
  });

  it('answers map and place endpoints', async () => {
    const maps = await get('/maps');
    await get('/maps/styles/{style_id}.json', `/maps/styles/${maps.styles[0].id}.json`);
    const places = await get('/places/search', '/places/search?q=hospital&lat=44.47&lon=-73.21');
    expect(places.results.length).toBeGreaterThan(0);
    await get('/places/{place_id}', `/places/${encodeURIComponent(places.results[0].id)}`);
    await get('/places/nearest', '/places/nearest?group=hospital&lat=44.47&lon=-73.21');
    await get('/places/categories');
    await get('/addresses/search', '/addresses/search?q=main');
    await get('/reverse', '/reverse?lat=44.4759&lon=-73.2121');
    await get('/divisions/search', '/divisions/search?q=burl');
  });

  it('streams an Ask answer whose events match the contract', async () => {
    await get('/ask');
    const created = await call('/api/v1/ask/sessions', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ title: 'Cold' }),
    });
    expect(created.status).toBe(201);
    const session = await created.json();
    check('/ask/sessions', 'post', '201', session);
    await get('/ask/sessions');

    const res = await call(`/api/v1/ask/sessions/${session.id}/messages`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
      body: JSON.stringify({ content: 'How do I treat hypothermia?' }),
    });
    expect(res.status).toBe(200);
    expect(res.headers.get('content-type')).toMatch(/^text\/event-stream/);
    const types: string[] = [];
    let messageId = '';
    for await (const { id, event } of readAskEvents(res.body!)) {
      expect(Number(id)).toBe(types.length + 1);
      check('/ask/sessions/{session_id}/messages', 'post', '200', event, 'text/event-stream');
      types.push(event.type);
      messageId = event.message_id;
    }
    expect(types).toContain('citation');
    expect(types.at(-1)).toBe('done');

    const full = await get('/ask/sessions/{session_id}', `/ask/sessions/${session.id}`);
    expect(full.messages.map((m: { role: string }) => m.role)).toEqual(['user', 'assistant']);

    const replay = await call(`/api/v1/ask/sessions/${session.id}/messages/${messageId}/events`, {
      headers: { Accept: 'text/event-stream' },
    });
    const replayed = [];
    for await (const { event } of readAskEvents(replay.body!)) replayed.push(event.type);
    expect(replayed).toEqual(['done']);
  }, 30_000);
});
