import type { AskEvent, AskSession, AskSessionSummary, Citation, Message, Problem, ToolCall, ToolName } from '../src/api/types';
import { BOOKS, LIBRARY_DOCUMENTS, articleUrl, ulid, type StoredDocument } from './data.ts';
import { PLACES } from './geo.ts';

/**
 * A pretend local model: sessions per client cookie, answers streamed as Ask events with tool calls and citations,
 * stored so a client can re-attach with `Last-Event-ID`, a stop button and a one-at-a-time queue.
 */

export interface StoredEvent {
  id: number;
  event: AskEvent;
}

interface Answer {
  sessionId: string;
  message: Message;
  events: StoredEvent[];
  listeners: Set<(e: StoredEvent) => void>;
  stop: boolean;
}

interface SessionRecord {
  id: string;
  client: string;
  title: string;
  created_at: string;
  updated_at: string;
  messages: Message[];
  documents: StoredDocument[];
  answering: Answer | null;
}

let counter = 100;
const nextId = (prefix: string) => ulid(prefix, counter++);

const sessions = new Map<string, SessionRecord>();
const answers = new Map<string, Answer>();
let queueTail: Promise<void> = Promise.resolve();
let waiting = 0;

export const MODEL = 'qwen3:8b';

export function resetAsk(): void {
  sessions.clear();
  answers.clear();
  queueTail = Promise.resolve();
  waiting = 0;
}

function now(): string {
  return new Date().toISOString();
}

function summary(s: SessionRecord): AskSessionSummary {
  const last = [...s.messages].reverse().find((m) => m.role === 'assistant' && m.content);
  return {
    id: s.id,
    title: s.title,
    state: s.answering ? (s.answering.message.state === 'queued' ? 'queued' : 'generating') : 'idle',
    message_count: s.messages.length,
    preview: last ? last.content.replace(/[#*>[\]\d]+/g, '').trim().slice(0, 120) : null,
    created_at: s.created_at,
    updated_at: s.updated_at,
  };
}

export function publicDocument(d: StoredDocument) {
  const { text: _t, data: _d, ...doc } = d;
  return doc;
}

export function sessionView(s: SessionRecord): AskSession {
  const expires = new Date(Date.parse(s.updated_at) + 30 * 86_400_000).toISOString();
  return { ...summary(s), messages: s.messages, documents: s.documents.map(publicDocument), expires_at: expires };
}

export function listSessions(client: string, limit: number, offset: number) {
  const all = [...sessions.values()].filter((s) => s.client === client).sort((a, b) => b.updated_at.localeCompare(a.updated_at));
  const page = all.slice(offset, offset + limit);
  return { sessions: page.map(summary), total: all.length, next_offset: offset + limit < all.length ? offset + limit : null };
}

export function createSession(client: string, title?: string): SessionRecord {
  const s: SessionRecord = {
    id: nextId('ses'),
    client,
    title: title?.trim() || 'New conversation',
    created_at: now(),
    updated_at: now(),
    messages: [],
    documents: [],
    answering: null,
  };
  sessions.set(s.id, s);
  return s;
}

export function getSession(client: string, id: string): SessionRecord | null {
  const s = sessions.get(id);
  return s && s.client === client ? s : null;
}

export function deleteSession(s: SessionRecord): void {
  if (s.answering) s.answering.stop = true;
  sessions.delete(s.id);
}

export function getAnswer(s: SessionRecord, messageId: string): Answer | null {
  const a = answers.get(messageId);
  return a && a.sessionId === s.id ? a : null;
}

export function queueDepth(): number {
  return waiting;
}

function emit(answer: Answer, event: AskEvent): void {
  const stored = { id: answer.events.length + 1, event };
  answer.events.push(stored);
  for (const l of answer.listeners) l(stored);
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

interface StowPlan {
  thinking: string;
  tools: { name: ToolName; arguments: Record<string, unknown>; summary: string; count: number }[];
  citations: Omit<Citation, 'n'>[];
  text: string;
}

function libraryCitation(bookId: string, path: string, snippet: string): Omit<Citation, 'n'> {
  const book = BOOKS.find((b) => b.id === bookId)!;
  const article = book.articles.find((a) => a.path === path)!;
  return { kind: 'library', title: article.title, url: articleUrl(book, article), snippet, source_title: book.title, book_id: book.id };
}

function placeCitation(name: string): Omit<Citation, 'n'> {
  const p = PLACES.find((x) => x.name === name)!;
  return {
    kind: 'place',
    title: p.name,
    url: `/#/maps?place=${p.id}`,
    snippet: [p.number, p.street].filter(Boolean).join(' ') || null,
    place_id: p.id,
    location: { lat: p.lat, lon: p.lon },
  };
}

function stowPlanFor(question: string, docs: StoredDocument[]): StowPlan {
  const q = question.toLowerCase();
  if (/hypotherm|cold|freez/.test(q)) {
    return {
      thinking: 'They are asking about someone who is very cold. I should check the medical books for hypothermia first aid, then find the nearest hospital on the map.',
      tools: [
        { name: 'search_library', arguments: { query: 'hypothermia first aid' }, summary: 'Found 3 pages in 2 books', count: 3 },
        { name: 'read_article', arguments: { url: '/library/content/wikipedia_en_medicine_maxi/A/Hypothermia' }, summary: 'Read “Hypothermia”', count: 1 },
        { name: 'search_places', arguments: { group: 'hospital', near: 'Burlington' }, summary: 'Found 1 hospital nearby', count: 1 },
      ],
      citations: [
        libraryCitation('wikipedia_en_medicine_maxi', 'A/Hypothermia', 'Hypothermia is defined as a body core temperature below 35.0 °C (95.0 °F).'),
        libraryCitation('mdwiki_en_all_maxi', 'Hypothermia', 'In the field, rewarm the trunk first: the chest, neck, head and groin.'),
        placeCitation('Lakeview Medical Center'),
      ],
      text:
        '**Hypothermia** is when the body loses heat faster than it makes it, so the core temperature drops below 35 °C (95 °F) [1].\n\n' +
        '### What to do now\n\n' +
        '1. Move the person somewhere warm and dry, handle them gently and remove wet clothing [1].\n' +
        '2. Warm the centre of the body first: chest, neck, head and groin, with dry blankets or skin-to-skin contact [2].\n' +
        '3. Give warm, sweet drinks only if they are fully awake and can swallow.\n' +
        "4. Don't rub their arms or legs, and don't put them in a hot bath [2].\n\n" +
        '### Get help\n\n' +
        'If they are confused, very drowsy or have stopped shivering, treat it as an emergency. The nearest hospital on your maps is **Lakeview Medical Center** on Colchester Avenue [3].\n\n' +
        '> This is general first-aid information from your offline library, not medical advice.',
    };
  }
  if (/water|purif|boil|drink/.test(q)) {
    return {
      thinking: 'Water safety. Appropedia covers solar disinfection and the preparedness guides cover boiling. A drinking water point on the map would help too.',
      tools: [
        { name: 'search_library', arguments: { query: 'make water safe to drink' }, summary: 'Found 4 pages in 2 books', count: 4 },
        { name: 'search_places', arguments: { group: 'water' }, summary: 'Found 1 drinking water point', count: 1 },
      ],
      citations: [
        libraryCitation('zimgit-water_en', 'Boiling_water', 'Bring water to a rolling boil for one minute.'),
        libraryCitation('appropedia_en_all_maxi', 'A/Solar_water_disinfection', 'Lay clear PET bottles in full sun for at least six hours.'),
        placeCitation('Waterfront Drinking Water Station'),
      ],
      text:
        'The surest way to make water safe is to **boil it**: bring it to a rolling boil for one minute, or three minutes above 2,000 m, then let it cool in a clean, covered container [1].\n\n' +
        "If you can't boil it, **solar disinfection** works for clear water: fill clear plastic bottles and leave them in full sun for six hours, or two days if it's cloudy [2]. Filter cloudy water through a cloth first.\n\n" +
        'There is a drinking water station on the waterfront near Main Street [3].',
    };
  }
  const allDocs = [...docs, ...LIBRARY_DOCUMENTS];
  const doc = allDocs.find((d) => q.split(/\W+/).some((w) => w.length > 3 && d.text.toLowerCase().includes(w)));
  if (doc && /stow_plan|meet|generator|document|my /.test(q)) {
    const line = doc.text.split('\n').find((l) => q.split(/\W+/).some((w) => w.length > 3 && l.toLowerCase().includes(w))) ?? doc.text.split('\n')[0]!;
    return {
      thinking: `This is about their own documents. I'll search them.`,
      tools: [{ name: 'search_my_docs', arguments: { query: question.slice(0, 60) }, summary: `Found 1 match in “${doc.title}”`, count: 1 }],
      citations: [{ kind: 'document', title: doc.title, url: doc.url, snippet: line.slice(0, 160), document_id: doc.id, page: null }],
      text: `Your document **${doc.title}** says:\n\n> ${line.replace(/^#+\s*/, '')}\n\nThat's the most relevant part I found [1].`,
    };
  }
  const words = q.split(/\W+/).filter((w) => w.length > 3);
  for (const book of BOOKS) {
    for (const article of book.articles) {
      const hay = `${article.title} ${article.body.join(' ')}`.toLowerCase();
      if (words.some((w) => hay.includes(w))) {
        return {
          thinking: `Searching the library for “${words.join(' ')}”.`,
          tools: [{ name: 'search_library', arguments: { query: words.join(' ') }, summary: `Found “${article.title}”`, count: 1 }],
          citations: [libraryCitation(book.id, article.path, article.body[0]!.slice(0, 140))],
          text: `Here's what your library says about **${article.title}**:\n\n${article.body[0]} [1]`,
        };
      }
    }
  }
  return {
    thinking: 'Nothing obvious in the library; I will answer briefly and suggest where to look.',
    tools: [{ name: 'search_library', arguments: { query: question.slice(0, 60) }, summary: 'No matching pages', count: 0 }],
    citations: [],
    text: `I couldn't find anything about that in your offline library. Try the **Library** search with different words, or ask about first aid, water, shelter or repairs.`,
  };
}

function chunks(text: string): string[] {
  return text.match(/\s*\S{1,6}/g) ?? [text];
}

export interface StartResult {
  answer: Answer;
  userMessage: Message;
}

export function startAnswer(s: SessionRecord, content: string, think: boolean, tools: ToolName[] | undefined): StartResult {
  const userMessage: Message = {
    id: nextId('msg'),
    role: 'user',
    content,
    state: 'complete',
    created_at: now(),
    finished_at: now(),
    citations: [],
    tool_calls: [],
  };
  const message: Message = {
    id: nextId('msg'),
    role: 'assistant',
    content: '',
    thinking: think ? '' : null,
    state: 'queued',
    model: MODEL,
    created_at: now(),
    finished_at: null,
    citations: [],
    tool_calls: [],
    usage: null,
    error: null,
  };
  if (s.messages.length === 0 && s.title === 'New conversation') s.title = content.trim().replace(/\s+/g, ' ').slice(0, 60);
  s.messages.push(userMessage, message);
  s.updated_at = now();
  const answer: Answer = { sessionId: s.id, message, events: [], listeners: new Set(), stop: false };
  answers.set(message.id, answer);
  s.answering = answer;

  const position = waiting;
  waiting++;
  if (position > 0) emit(answer, { type: 'queued', message_id: message.id, position, depth: waiting });
  const run = queueTail.then(() => generate(s, answer, userMessage, content, think, tools));
  queueTail = run.catch(() => undefined);
  return { answer, userMessage };
}

async function generate(s: SessionRecord, answer: Answer, user: Message, content: string, think: boolean, allowed?: ToolName[]): Promise<void> {
  const m = answer.message;
  const slow = /\bslow\b/i.test(content);
  const fail = /\bfail\b/i.test(content);
  const delay = slow ? 160 : 12;
  const started = Date.now();
  try {
    m.state = 'generating';
    emit(answer, { type: 'start', message_id: m.id, user_message_id: user.id, model: MODEL });
    const stowPlan = stowPlanFor(content, s.documents);
    if (think) {
      for (const piece of chunks(stowPlan.thinking)) {
        if (answer.stop) break;
        m.thinking = (m.thinking ?? '') + piece;
        emit(answer, { type: 'thinking', message_id: m.id, text: piece });
        await sleep(delay / 2);
      }
    }
    let round = 1;
    for (const tool of stowPlan.tools) {
      if (answer.stop) break;
      if (allowed && !allowed.includes(tool.name)) continue;
      const call: ToolCall = { id: `call_${counter++}`, name: tool.name, arguments: tool.arguments, round, state: 'running' };
      m.tool_calls.push(call);
      emit(answer, { type: 'tool_call', message_id: m.id, call: { ...call } });
      await sleep(slow ? 600 : 60);
      Object.assign(call, { state: 'ok', summary: tool.summary, result_count: tool.count, duration_ms: slow ? 600 : 60 });
      emit(answer, { type: 'tool_result', message_id: m.id, call: { ...call } });
      round++;
    }
    if (fail && !answer.stop) {
      const problem: Problem = { type: 'urn:snug-harbor:problem:internal', title: 'The model stopped unexpectedly', status: 500, code: 'internal', detail: 'Ollama closed the connection.' };
      m.state = 'failed';
      m.error = problem;
      m.finished_at = now();
      emit(answer, { type: 'error', message_id: m.id, problem });
      return;
    }
    stowPlan.citations.forEach((c, i) => {
      if (answer.stop) return;
      const citation = { ...c, n: i + 1 } as Citation;
      m.citations.push(citation);
      emit(answer, { type: 'citation', message_id: m.id, citation });
    });
    for (const piece of chunks(stowPlan.text)) {
      if (answer.stop) break;
      m.content += piece;
      emit(answer, { type: 'token', message_id: m.id, text: piece });
      await sleep(delay);
    }
    m.state = answer.stop ? 'stopped' : 'complete';
    m.finished_at = now();
    const tokens = Math.round(m.content.length / 4);
    const duration = Date.now() - started;
    m.usage = { prompt_tokens: 812, completion_tokens: tokens, duration_ms: duration, tokens_per_second: Math.round((tokens / Math.max(duration, 1)) * 10000) / 10 };
    emit(answer, { type: 'done', message_id: m.id, message: structuredClone(m) });
  } finally {
    waiting--;
    if (s.answering === answer) s.answering = null;
    s.updated_at = now();
  }
}

export function addDocument(s: SessionRecord, doc: StoredDocument): void {
  s.documents.push(doc);
  setTimeout(() => {
    doc.state = 'ready';
    doc.pages = doc.media_type === 'application/pdf' ? 1 : null;
  }, 800);
}
