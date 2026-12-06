import type { AskEvent, Citation, Message, Problem, ToolCall } from '../api/types';

export interface QueueInfo {
  position: number;
  depth: number;
}

export interface ChatState {
  messages: Message[];
  /** Where the current answer is waiting in the queue, while `queued`. */
  queue: QueueInfo | null;
  /** The id of the optimistic user message, until the `start` event names it. */
  pendingUserId: string | null;
}

export const emptyChat: ChatState = { messages: [], queue: null, pendingUserId: null };

const FINISHED = new Set<Message['state']>(['complete', 'stopped', 'failed']);

export function isFinished(message: Message): boolean {
  return FINISHED.has(message.state);
}

export function newAssistantMessage(id: string, now: string): Message {
  return {
    id,
    role: 'assistant',
    content: '',
    thinking: null,
    state: 'queued',
    created_at: now,
    finished_at: null,
    citations: [],
    tool_calls: [],
  };
}

export function addUserMessage(state: ChatState, id: string, content: string, now: string): ChatState {
  const message: Message = {
    id,
    role: 'user',
    content,
    state: 'complete',
    created_at: now,
    finished_at: now,
    citations: [],
    tool_calls: [],
  };
  return { ...state, messages: [...state.messages, message], pendingUserId: id };
}

/** Clears an unfinished answer before its events are replayed from the start. */
export function resetForReplay(state: ChatState, messageId: string): ChatState {
  return {
    ...state,
    messages: state.messages.map((m) =>
      m.id === messageId && !isFinished(m) ? { ...m, content: '', thinking: null, citations: [], tool_calls: [] } : m,
    ),
  };
}

/** Removes the optimistic user message after the server refused it. */
export function dropPendingUser(state: ChatState): ChatState {
  if (!state.pendingUserId) return state;
  return { ...state, messages: state.messages.filter((m) => m.id !== state.pendingUserId), pendingUserId: null };
}

function upsertCall(calls: ToolCall[], call: ToolCall): ToolCall[] {
  const i = calls.findIndex((c) => c.id === call.id);
  if (i === -1) return [...calls, call];
  const next = calls.slice();
  next[i] = { ...calls[i], ...call };
  return next;
}

function upsertCitation(citations: Citation[], citation: Citation): Citation[] {
  const rest = citations.filter((c) => c.n !== citation.n);
  return [...rest, citation].sort((a, b) => a.n - b.n);
}

function updateAnswer(state: ChatState, event: AskEvent, now: string, update: (m: Message) => Message): ChatState {
  const i = state.messages.findIndex((m) => m.id === event.message_id);
  const messages = state.messages.slice();
  if (i === -1) {
    messages.push(update(newAssistantMessage(event.message_id, now)));
  } else {
    const current = messages[i]!;
    // A replayed stream can repeat events of an answer that already finished; the final message wins.
    if (isFinished(current) && event.type !== 'done') return state;
    messages[i] = update(current);
  }
  return { ...state, messages };
}

/** Applies one Ask stream event to the chat. Pure, so the same function handles live streams and replays. */
export function applyAskEvent(state: ChatState, event: AskEvent, now: string = new Date().toISOString()): ChatState {
  switch (event.type) {
    case 'queued':
      return {
        ...updateAnswer(state, event, now, (m) => ({ ...m, state: 'queued' })),
        queue: { position: event.position, depth: event.depth },
      };
    case 'start': {
      let next = updateAnswer(state, event, now, (m) => ({ ...m, state: 'generating', model: event.model }));
      if (next.pendingUserId) {
        const pending = next.pendingUserId;
        next = {
          ...next,
          messages: next.messages.map((m) => (m.id === pending ? { ...m, id: event.user_message_id } : m)),
        };
      }
      return { ...next, queue: null, pendingUserId: null };
    }
    case 'thinking':
      return updateAnswer(state, event, now, (m) => ({ ...m, state: 'generating', thinking: (m.thinking ?? '') + event.text }));
    case 'token':
      return updateAnswer(state, event, now, (m) => ({ ...m, state: 'generating', content: m.content + event.text }));
    case 'tool_call':
    case 'tool_result':
      return updateAnswer(state, event, now, (m) => ({
        ...m,
        state: 'generating',
        tool_calls: upsertCall(m.tool_calls, event.call),
      }));
    case 'citation':
      return updateAnswer(state, event, now, (m) => ({ ...m, citations: upsertCitation(m.citations, event.citation) }));
    case 'done':
      return { ...updateAnswer(state, event, now, () => event.message), queue: null, pendingUserId: null };
    case 'error':
      return {
        ...updateAnswer(state, event, now, (m) => ({ ...m, state: 'failed', error: event.problem, finished_at: now })),
        queue: null,
        pendingUserId: null,
      };
    default:
      return state;
  }
}

export function isTerminal(event: AskEvent): boolean {
  return event.type === 'done' || event.type === 'error';
}

export function lastUnfinishedAnswer(messages: Message[]): Message | null {
  const last = messages[messages.length - 1];
  return last && last.role === 'assistant' && !isFinished(last) ? last : null;
}

export function problemMessage(problem: Problem | null | undefined): string {
  if (!problem) return 'Something went wrong.';
  return problem.detail || problem.title;
}
