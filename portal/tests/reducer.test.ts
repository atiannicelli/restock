import { describe, expect, it } from 'vitest';
import type { AskEvent, Message } from '../src/api/types';
import {
  addUserMessage,
  applyAskEvent,
  dropPendingUser,
  emptyChat,
  lastUnfinishedAnswer,
  resetForReplay,
  type ChatState,
} from '../src/ask/reducer';

const NOW = '2026-11-20T10:00:00Z';
const citation = { n: 1, kind: 'library', title: 'Hypothermia', url: '/library/content/wikem/A/Hypothermia' } as const;

function run(state: ChatState, events: AskEvent[]): ChatState {
  return events.reduce((s, e) => applyAskEvent(s, e, NOW), state);
}

const stream: AskEvent[] = [
  { type: 'queued', message_id: 'a1', position: 2, depth: 3 },
  { type: 'start', message_id: 'a1', model: 'qwen3:8b', user_message_id: 'u1' },
  { type: 'thinking', message_id: 'a1', text: 'Cold ' },
  { type: 'thinking', message_id: 'a1', text: 'exposure.' },
  { type: 'tool_call', message_id: 'a1', call: { id: 't1', name: 'search_library', state: 'running', arguments: {} } },
  { type: 'tool_result', message_id: 'a1', call: { id: 't1', name: 'search_library', state: 'ok', summary: '3 articles' } },
  { type: 'token', message_id: 'a1', text: 'Warm them ' },
  { type: 'citation', message_id: 'a1', citation },
  { type: 'token', message_id: 'a1', text: 'slowly [1].' },
] as AskEvent[];

describe('applyAskEvent', () => {
  it('builds an answer from a live stream and names the optimistic user message', () => {
    const queued = applyAskEvent(addUserMessage(emptyChat, 'local-1', 'cold?', NOW), stream[0]!, NOW);
    expect(queued.queue).toEqual({ position: 2, depth: 3 });

    const state = run(addUserMessage(emptyChat, 'local-1', 'cold?', NOW), stream);
    expect(state.pendingUserId).toBeNull();
    expect(state.queue).toBeNull();
    expect(state.messages.map((m) => m.id)).toEqual(['u1', 'a1']);
    const answer = state.messages[1]!;
    expect(answer).toMatchObject({ state: 'generating', model: 'qwen3:8b', thinking: 'Cold exposure.', content: 'Warm them slowly [1].' });
    expect(answer.tool_calls).toEqual([{ id: 't1', name: 'search_library', state: 'ok', arguments: {}, summary: '3 articles' }]);
    expect(answer.citations).toEqual([citation]);
    expect(lastUnfinishedAnswer(state.messages)?.id).toBe('a1');
  });

  it('replaces the answer with the final message on done', () => {
    const final: Message = {
      id: 'a1',
      role: 'assistant',
      content: 'Warm them slowly [1].',
      state: 'complete',
      created_at: NOW,
      finished_at: NOW,
      citations: [citation],
      tool_calls: [],
    } as Message;
    const state = run(emptyChat, [...stream, { type: 'done', message_id: 'a1', message: final } as AskEvent]);
    expect(state.messages.at(-1)).toEqual(final);
    expect(lastUnfinishedAnswer(state.messages)).toBeNull();
    // Replaying a finished answer's events must not change it.
    expect(applyAskEvent(state, stream[6]!, NOW)).toBe(state);
  });

  it('marks an answer failed on error', () => {
    const problem = { type: 'about:blank', title: 'Model crashed', status: 500, code: 'internal' };
    const state = run(emptyChat, [stream[1]!, { type: 'error', message_id: 'a1', problem } as AskEvent]);
    expect(state.messages.at(-1)).toMatchObject({ state: 'failed', error: problem, finished_at: NOW });
  });

  it('clears an unfinished answer so a replay from the start does not duplicate text', () => {
    const partial = run(emptyChat, stream);
    const replayed = run(resetForReplay(partial, 'a1'), stream);
    expect(replayed.messages.at(-1)!.content).toBe('Warm them slowly [1].');
    expect(replayed.messages.at(-1)!.thinking).toBe('Cold exposure.');
  });

  it('drops the optimistic user message when the server refuses it', () => {
    const state = addUserMessage(emptyChat, 'local-1', 'hello', NOW);
    expect(dropPendingUser(state).messages).toEqual([]);
    expect(dropPendingUser(emptyChat)).toBe(emptyChat);
  });
});
