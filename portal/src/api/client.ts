import type {
  AddressResults,
  AskInfo,
  AskSession,
  AskSessionList,
  BookList,
  Book,
  Category,
  DivisionResults,
  DivisionSubtype,
  Document,
  EmergencyGroup,
  FileList,
  LearnInfo,
  LibrarySearchResults,
  LibrarySuggestion,
  MapsInfo,
  MapStyleDocument,
  MediaInfo,
  PhotosInfo,
  MessageCreate,
  NearestResults,
  Place,
  PlaceCategories,
  PlaceResults,
  Problem,
  ReverseResult,
  SearchGroupId,
  Section,
  Source,
  Status,
  UnifiedSearchResults,
} from './types';

export const API_BASE = '/api/v1';

export class ApiError extends Error {
  readonly status: number;
  readonly problem: Problem;
  /** Seconds from `Retry-After`, for `rate_limited` and `queue_full`. */
  readonly retryAfter: number | null;

  constructor(status: number, problem: Problem, retryAfter: number | null = null) {
    super(problem.detail || problem.title);
    this.name = 'ApiError';
    this.status = status;
    this.problem = problem;
    this.retryAfter = retryAfter;
  }

  get code(): string {
    return this.problem.code;
  }
}

export function isApiError(err: unknown, code?: string): err is ApiError {
  return err instanceof ApiError && (code === undefined || err.code === code);
}

export function isAbort(err: unknown): boolean {
  return err instanceof DOMException && err.name === 'AbortError';
}

type QueryValue = string | number | boolean | null | undefined | readonly string[];
export type Query = Record<string, QueryValue>;

export function buildUrl(path: string, query?: Query): string {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query ?? {})) {
    if (value === undefined || value === null || value === '') continue;
    if (Array.isArray(value)) {
      if (value.length) params.set(key, value.join(','));
    } else {
      params.set(key, String(value));
    }
  }
  const qs = params.toString();
  return `${API_BASE}${path}${qs ? `?${qs}` : ''}`;
}

function parseRetryAfter(value: string | null): number | null {
  if (!value) return null;
  const seconds = Number(value);
  if (Number.isFinite(seconds)) return Math.max(0, seconds);
  const date = Date.parse(value);
  return Number.isNaN(date) ? null : Math.max(0, Math.round((date - Date.now()) / 1000));
}

async function readProblem(res: Response): Promise<Problem> {
  const fallback: Problem = {
    type: 'about:blank',
    title: res.statusText || 'Request failed',
    status: res.status,
    code: res.status >= 500 ? 'internal' : 'bad_request',
  };
  const type = res.headers.get('Content-Type') ?? '';
  if (!type.includes('json')) return fallback;
  try {
    const body = (await res.json()) as Partial<Problem>;
    return { ...fallback, ...body, code: body.code ?? fallback.code };
  } catch {
    return fallback;
  }
}

export interface RequestOptions extends Omit<RequestInit, 'body'> {
  query?: Query;
  json?: unknown;
  body?: BodyInit;
}

/**
 * Sends a request to the portal API. Ask operations without the `harbor_client` cookie get `client_required`,
 * whose response sets the cookie, so that one is retried once.
 */
export async function request(path: string, options: RequestOptions = {}): Promise<Response> {
  const { query, json, headers, ...init } = options;
  const finalHeaders = new Headers(headers);
  if (!finalHeaders.has('Accept')) finalHeaders.set('Accept', 'application/json');
  let body = options.body;
  if (json !== undefined) {
    finalHeaders.set('Content-Type', 'application/json');
    body = JSON.stringify(json);
  }
  const send = () =>
    fetch(buildUrl(path, query), { credentials: 'same-origin', ...init, headers: finalHeaders, body });

  let res = await send();
  if (res.status === 401) {
    const problem = await readProblem(res);
    if (problem.code !== 'client_required') throw new ApiError(res.status, problem);
    res = await send();
  }
  if (!res.ok) {
    throw new ApiError(res.status, await readProblem(res), parseRetryAfter(res.headers.get('Retry-After')));
  }
  return res;
}

export async function getJSON<T>(path: string, query?: Query, signal?: AbortSignal): Promise<T> {
  const res = await request(path, { query, signal });
  return (await res.json()) as T;
}

async function sendJSON<T>(method: string, path: string, json?: unknown): Promise<T> {
  const res = await request(path, { method, json });
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

export interface LibrarySearchQuery {
  q: string;
  books?: string[];
  lang?: string;
  limit?: number;
  offset?: number;
}

export type NearQuery = {
  lat?: number;
  lon?: number;
};

export const api = {
  status: (signal?: AbortSignal) => getJSON<Status>('/status', undefined, signal),
  sections: (signal?: AbortSignal) => getJSON<{ sections: Section[] }>('/sections', undefined, signal),

  books: (query: { lang?: string; category?: Category; q?: string } = {}, signal?: AbortSignal) =>
    getJSON<BookList>('/library/books', query, signal),
  book: (id: string, signal?: AbortSignal) =>
    getJSON<Book>(`/library/books/${encodeURIComponent(id)}`, undefined, signal),
  librarySearch: (query: LibrarySearchQuery, signal?: AbortSignal) =>
    getJSON<LibrarySearchResults>('/library/search', { ...query }, signal),
  librarySuggest: (query: { q: string; book?: string; lang?: string; limit?: number }, signal?: AbortSignal) =>
    getJSON<{ suggestions: LibrarySuggestion[] }>('/library/suggest', query, signal),

  search: (
    query: { q: string; groups?: SearchGroupId[]; lang?: string; limit?: number } & NearQuery,
    signal?: AbortSignal,
  ) => getJSON<UnifiedSearchResults>('/search', query, signal),

  maps: (signal?: AbortSignal) => getJSON<MapsInfo>('/maps', undefined, signal),
  mapStyle: (url: string, signal?: AbortSignal) => fetchStyle(url, signal),
  places: (
    query: NearQuery & { q?: string; bbox?: string; category?: string; group?: EmergencyGroup; limit?: number; offset?: number },
    signal?: AbortSignal,
  ) => getJSON<PlaceResults>('/places/search', query, signal),
  nearest: (
    query: { lat: number; lon: number; group: EmergencyGroup; radius_m?: number; limit?: number },
    signal?: AbortSignal,
  ) => getJSON<NearestResults>('/places/nearest', { ...query }, signal),
  placeCategories: (signal?: AbortSignal) => getJSON<PlaceCategories>('/places/categories', undefined, signal),
  place: (id: string, signal?: AbortSignal) =>
    getJSON<Place>(`/places/${encodeURIComponent(id)}`, undefined, signal),
  addresses: (query: NearQuery & { q: string; bbox?: string; limit?: number; offset?: number }, signal?: AbortSignal) =>
    getJSON<AddressResults>('/addresses/search', { ...query }, signal),
  reverse: (query: { lat: number; lon: number; radius_m?: number }, signal?: AbortSignal) =>
    getJSON<ReverseResult>('/reverse', { ...query }, signal),
  divisions: (
    query: NearQuery & { q: string; subtype?: DivisionSubtype; limit?: number; offset?: number },
    signal?: AbortSignal,
  ) => getJSON<DivisionResults>('/divisions/search', { ...query }, signal),

  ask: (signal?: AbortSignal) => getJSON<AskInfo>('/ask', undefined, signal),
  askSessions: (query: { limit?: number; offset?: number } = {}, signal?: AbortSignal) =>
    getJSON<AskSessionList>('/ask/sessions', query, signal),
  createAskSession: (title?: string) => sendJSON<AskSession>('POST', '/ask/sessions', title ? { title } : {}),
  askSession: (id: string, signal?: AbortSignal) =>
    getJSON<AskSession>(`/ask/sessions/${encodeURIComponent(id)}`, undefined, signal),
  renameAskSession: (id: string, title: string) =>
    sendJSON<AskSession>('PATCH', `/ask/sessions/${encodeURIComponent(id)}`, { title }),
  deleteAskSession: (id: string) => sendJSON<void>('DELETE', `/ask/sessions/${encodeURIComponent(id)}`),
  /** Starts an answer. The response body is the event stream; read it with `readAskEvents`. */
  sendMessage: (sessionId: string, body: MessageCreate, signal?: AbortSignal) =>
    request(`/ask/sessions/${encodeURIComponent(sessionId)}/messages`, {
      method: 'POST',
      json: body,
      signal,
      headers: { Accept: 'text/event-stream' },
    }),
  /** Re-attaches to an answer's events after `lastEventId`, or from the start. */
  answerEvents: (sessionId: string, messageId: string, lastEventId?: string, signal?: AbortSignal) =>
    request(`/ask/sessions/${encodeURIComponent(sessionId)}/messages/${encodeURIComponent(messageId)}/events`, {
      signal,
      headers: { Accept: 'text/event-stream', ...(lastEventId ? { 'Last-Event-ID': lastEventId } : {}) },
    }),
  stopAnswer: (sessionId: string) => sendJSON<void>('POST', `/ask/sessions/${encodeURIComponent(sessionId)}/stop`),
  sessionDocuments: (sessionId: string, signal?: AbortSignal) =>
    getJSON<{ documents: Document[] }>(`/ask/sessions/${encodeURIComponent(sessionId)}/documents`, undefined, signal),
  sessionDocument: (sessionId: string, documentId: string, signal?: AbortSignal) =>
    getJSON<Document>(
      `/ask/sessions/${encodeURIComponent(sessionId)}/documents/${encodeURIComponent(documentId)}`,
      undefined,
      signal,
    ),
  uploadDocument: async (sessionId: string, file: File, title?: string) => {
    const form = new FormData();
    form.set('file', file, file.name);
    if (title) form.set('title', title);
    const res = await request(`/ask/sessions/${encodeURIComponent(sessionId)}/documents`, { method: 'POST', body: form });
    return (await res.json()) as Document;
  },
  deleteDocument: (sessionId: string, documentId: string) =>
    sendJSON<void>('DELETE', `/ask/sessions/${encodeURIComponent(sessionId)}/documents/${encodeURIComponent(documentId)}`),

  documents: (query: { q?: string } = {}, signal?: AbortSignal) =>
    getJSON<{ documents: Document[] }>('/documents', query, signal),
  files: (
    query: { store_id?: string; category?: Category; q?: string; limit?: number; offset?: number } = {},
    signal?: AbortSignal,
  ) => getJSON<FileList>('/files', query, signal),
  sources: (signal?: AbortSignal) => getJSON<{ sources: Source[] }>('/sources', undefined, signal),
  learn: (signal?: AbortSignal) => getJSON<LearnInfo>('/learn', undefined, signal),
  media: (signal?: AbortSignal) => getJSON<MediaInfo>('/media', undefined, signal),
  photos: (signal?: AbortSignal) => getJSON<PhotosInfo>('/photos', undefined, signal),
};

/** Fetches a style by the URL `GET /maps` lists, which may be relative to the API or absolute. */
async function fetchStyle(url: string, signal?: AbortSignal): Promise<MapStyleDocument> {
  const path = url.startsWith(API_BASE) ? url.slice(API_BASE.length) : null;
  if (path !== null) return getJSON<MapStyleDocument>(path, undefined, signal);
  const res = await fetch(url, { credentials: 'same-origin', signal, headers: { Accept: 'application/json' } });
  if (!res.ok) throw new ApiError(res.status, await readProblem(res));
  return (await res.json()) as MapStyleDocument;
}
