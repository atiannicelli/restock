import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'preact/hooks';
import type { PageProps } from '../app';
import { api, isAbort, isApiError } from '../api/client';
import type { AskInfo, AskSession, Citation, Document, Message, ToolCall, ToolName } from '../api/types';
import {
  addUserMessage,
  applyAskEvent,
  dropPendingUser,
  emptyChat,
  isFinished,
  lastUnfinishedAnswer,
  problemMessage,
  resetForReplay,
  type ChatState,
} from '../ask/reducer';
import { followAnswer } from '../ask/stream';
import { Icon } from '../components/Icon';
import { ErrorView, Loading, Unavailable, errorText } from '../components/States';
import { formatBytes, formatRelative, pluralize } from '../lib/format';
import { useAsync, useDocumentTitle, useNow } from '../lib/hooks';
import { citationHref, renderMarkdown } from '../lib/markdown';
import { navigate } from '../router';

const NOTICE_KEY = 'harbor.ask-notice';
const DISCLAIMER =
  'Not medical advice. Answers can be wrong, including doses and dosages. Check them against the stocked references and, when you can, a professional.';

const SUGGESTIONS = [
  'How do I purify water without a filter?',
  'What are the signs of hypothermia and how do I treat it?',
  'Where is the nearest hospital?',
  'How do I splint a broken arm?',
];

const TOOL_TEXT: Record<ToolName, string> = {
  search_library: 'Searched the library',
  read_article: 'Read an article',
  search_places: 'Searched the map',
  search_my_docs: 'Searched your documents',
};

const POLL_MS = 2000;

function tempId(): string {
  return `local-${Date.now().toString(36)}-${Math.floor(Math.random() * 1e6).toString(36)}`;
}

function sessionTitle(question: string): string {
  const line = question.replace(/\s+/g, ' ').trim();
  return line.length > 60 ? `${line.slice(0, 57).trimEnd()}…` : line;
}

export default function Ask({ route }: PageProps) {
  const sessionId = route.params.get('session') ?? '';
  const prefill = route.params.get('q') ?? '';
  const info = useAsync((signal) => api.ask(signal), []);
  const sessions = useAsync((signal) => api.askSessions({ limit: 50 }, signal), []);
  const [chat, setChat] = useState<ChatState>(emptyChat);
  const [session, setSession] = useState<AskSession | null>(null);
  const [documents, setDocuments] = useState<Document[]>([]);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [loadingSession, setLoadingSession] = useState(false);
  const [banner, setBanner] = useState<string | null>(null);
  const [reconnecting, setReconnecting] = useState<number | null>(null);
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [text, setText] = useState(prefill);
  const [think, setThink] = useState(true);
  const [sidebar, setSidebar] = useState(false);
  const [renaming, setRenaming] = useState(false);

  const followRef = useRef<AbortController | null>(null);
  const loadedRef = useRef('');
  const stickRef = useRef(true);
  const textRef = useRef<HTMLTextAreaElement>(null);
  const fileRef = useRef<HTMLInputElement>(null);
  const menuRef = useRef<HTMLButtonElement>(null);
  const closeRef = useRef<HTMLButtonElement>(null);

  const askInfo = info.data;
  const unfinished = lastUnfinishedAnswer(chat.messages);
  const busy = sending || unfinished !== null;
  const canThink = Boolean(askInfo?.model?.capabilities.includes('thinking'));
  useDocumentTitle(session?.title && session.title !== 'New conversation' ? session.title : 'Ask');

  useEffect(() => {
    if (prefill) setText(prefill);
  }, [prefill]);

  useLayoutEffect(() => {
    if (!sidebar) return;
    closeRef.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      setSidebar(false);
      menuRef.current?.focus();
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [sidebar]);

  useEffect(() => {
    const onScroll = () => {
      stickRef.current = window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 160;
    };
    window.addEventListener('scroll', onScroll, { passive: true });
    return () => {
      window.removeEventListener('scroll', onScroll);
      followRef.current?.abort();
    };
  }, []);

  useEffect(() => {
    if (stickRef.current) window.scrollTo({ top: document.documentElement.scrollHeight });
  }, [chat.messages]);

  function stopFollowing() {
    followRef.current?.abort();
    followRef.current = null;
    setReconnecting(null);
  }

  async function follow(id: string, open: (signal: AbortSignal) => Promise<Response>, messageId?: string) {
    stopFollowing();
    const controller = new AbortController();
    followRef.current = controller;
    try {
      const result = await followAnswer({
        sessionId: id,
        open,
        messageId,
        signal: controller.signal,
        onEvent: (event) => {
          setReconnecting(null);
          setChat((c) => applyAskEvent(c, event));
        },
        onReconnect: (attempt) => setReconnecting(attempt),
      });
      if (result === 'lost') {
        setBanner("Lost touch with the answer. It may still be finishing on the Mac; reload this conversation to see it.");
      }
      if (result !== 'aborted') {
        setReconnecting(null);
        sessions.reload();
      }
      return result;
    } finally {
      if (followRef.current === controller) followRef.current = null;
      setStopping(false);
    }
  }

  // Load the conversation named in the link, and re-attach to an answer still being written.
  useEffect(() => {
    if (sessionId && sessionId === loadedRef.current) return;
    stopFollowing();
    setBanner(null);
    setLoadError(null);
    setRenaming(false);
    loadedRef.current = sessionId;
    if (!sessionId) {
      setChat(emptyChat);
      setSession(null);
      setDocuments([]);
      return;
    }
    const controller = new AbortController();
    setLoadingSession(true);
    api
      .askSession(sessionId, controller.signal)
      .then((s) => {
        setSession(s);
        setDocuments(s.documents);
        const open = lastUnfinishedAnswer(s.messages);
        let next: ChatState = { messages: s.messages, queue: null, pendingUserId: null };
        if (open) next = resetForReplay(next, open.id);
        setChat(next);
        stickRef.current = true;
        if (open) {
          void follow(s.id, (signal) => api.answerEvents(s.id, open.id, undefined, signal), open.id);
        }
      })
      .catch((err) => {
        if (isAbort(err)) return;
        setSession(null);
        setChat(emptyChat);
        setLoadError(err);
      })
      .finally(() => setLoadingSession(false));
    return () => controller.abort();
  }, [sessionId]);

  // Poll documents that are still being read.
  useEffect(() => {
    const id = session?.id;
    if (!id || !documents.some((d) => d.state === 'processing')) return;
    const timer = window.setTimeout(() => {
      api
        .sessionDocuments(id)
        .then((r) => setDocuments(r.documents))
        .catch(() => undefined);
    }, POLL_MS);
    return () => window.clearTimeout(timer);
  }, [session?.id, documents]);

  async function ensureSession(title: string): Promise<AskSession> {
    if (session) return session;
    const created = await api.createAskSession(title);
    loadedRef.current = created.id;
    setSession(created);
    setDocuments(created.documents);
    navigate('/ask', { session: created.id }, { replace: true });
    sessions.reload();
    return created;
  }

  async function send(raw: string) {
    const content = raw.trim();
    if (!content || busy || !askInfo?.available) return;
    setBanner(null);
    setSending(true);
    let target: AskSession;
    try {
      target = await ensureSession(sessionTitle(content));
    } catch (err) {
      setSending(false);
      setBanner(errorText(err));
      return;
    }
    setText('');
    stickRef.current = true;
    setChat((c) => addUserMessage(c, tempId(), content, new Date().toISOString()));
    try {
      await follow(target.id, (signal) =>
        api.sendMessage(target.id, { content, ...(canThink ? { think } : {}) }, signal),
      );
    } catch (err) {
      setChat((c) => dropPendingUser(c));
      setText(content);
      setBanner(isApiError(err) ? problemMessage(err.problem) : errorText(err));
    } finally {
      setSending(false);
      textRef.current?.focus();
    }
  }

  async function stop() {
    if (!session) return;
    setStopping(true);
    try {
      await api.stopAnswer(session.id);
    } catch (err) {
      setStopping(false);
      setBanner(errorText(err));
    }
  }

  async function rename(title: string) {
    if (!session) return;
    const next = title.trim();
    setRenaming(false);
    if (!next || next === session.title) return;
    try {
      setSession(await api.renameAskSession(session.id, next));
      sessions.reload();
    } catch (err) {
      setBanner(errorText(err));
    }
  }

  async function remove() {
    if (!session) return;
    if (!window.confirm(`Delete “${session.title}”? This can't be undone.`)) return;
    try {
      await api.deleteAskSession(session.id);
      sessions.reload();
      navigate('/ask');
    } catch (err) {
      setBanner(errorText(err));
    }
  }

  async function upload(files: FileList | null) {
    const uploads = askInfo?.uploads;
    if (!files?.length || !uploads?.allowed) return;
    setBanner(null);
    const room = uploads.max_files - documents.length;
    const chosen = [...files].slice(0, Math.max(0, room));
    if (chosen.length < files.length) {
      setBanner(`A conversation can hold up to ${pluralize(uploads.max_files, 'document')}.`);
    }
    if (!chosen.length) return;
    let target: AskSession;
    try {
      target = await ensureSession(chosen[0]!.name);
    } catch (err) {
      setBanner(errorText(err));
      return;
    }
    for (const file of chosen) {
      if (file.size > uploads.max_bytes) {
        setBanner(`${file.name} is larger than ${formatBytes(uploads.max_bytes)}.`);
        continue;
      }
      try {
        const doc = await api.uploadDocument(target.id, file);
        setDocuments((list) => [...list.filter((d) => d.id !== doc.id), doc]);
      } catch (err) {
        setBanner(`${file.name}: ${errorText(err)}`);
      }
    }
    if (fileRef.current) fileRef.current.value = '';
  }

  async function removeDocument(doc: Document) {
    if (!session) return;
    try {
      await api.deleteDocument(session.id, doc.id);
      setDocuments((list) => list.filter((d) => d.id !== doc.id));
    } catch (err) {
      setBanner(errorText(err));
    }
  }

  if (info.loading && !askInfo) return <Loading label="Loading Ask…" />;
  if (info.error || (askInfo && !askInfo.available)) {
    const reason = askInfo?.reason ?? (isApiError(info.error, 'section_unavailable') ? info.error.problem.reason : null);
    return (
      <div class="maps-message">
        <h1>Ask</h1>
        {reason || askInfo ? (
          <Unavailable reason={reason} title="Ask isn't available">
            <p>Ask needs a local AI model. Turn on Ask in the Snug Harbor app on the Mac and restock to download one.</p>
          </Unavailable>
        ) : (
          <ErrorView error={info.error} retry={info.reload} />
        )}
      </div>
    );
  }

  const title = session?.title ?? 'New conversation';

  return (
    <div class="ask">
      <aside
        class="ask-sidebar"
        id="ask-sessions"
        data-open={String(sidebar)}
        aria-label="Conversations"
      >
        <div class="ask-sidebar-head">
          <button
            type="button"
            class="button"
            onClick={() => {
              setSidebar(false);
              navigate('/ask');
              textRef.current?.focus();
            }}
          >
            <Icon name="plus" size={18} /> New conversation
          </button>
          <button
            type="button"
            ref={closeRef}
            class="icon-button ask-menu-button"
            aria-label="Close conversations"
            onClick={() => {
              setSidebar(false);
              menuRef.current?.focus();
            }}
          >
            <Icon name="close" />
          </button>
        </div>
        <SessionList
          list={sessions.data?.sessions ?? []}
          loading={sessions.loading}
          error={sessions.error}
          current={sessionId}
          onPick={() => setSidebar(false)}
        />
        {askInfo && (
          <p class="muted small">
            Conversations stay on the Snug Harbor Mac for {pluralize(askInfo.retention_days, 'day')} and only this browser
            can see them.
          </p>
        )}
      </aside>

      <div class="ask-main">
        <div class="ask-head">
          <button
            type="button"
            ref={menuRef}
            class="icon-button ask-menu-button"
            aria-label="Conversations"
            aria-expanded={sidebar}
            aria-controls="ask-sessions"
            onClick={() => setSidebar((open) => !open)}
          >
            <Icon name="menu" />
          </button>
          {renaming && session ? (
            <form
              class="rename"
              onSubmit={(e) => {
                e.preventDefault();
                const input = e.currentTarget.elements.namedItem('title') as HTMLInputElement;
                void rename(input.value);
              }}
            >
              <label class="visually-hidden" for="ask-title">
                Conversation name
              </label>
              <input
                id="ask-title"
                name="title"
                class="input"
                defaultValue={session.title}
                maxLength={200}
                ref={(el) => el?.focus()}
                onKeyDown={(e) => {
                  if (e.key === 'Escape') setRenaming(false);
                }}
              />
              <button type="submit" class="button button-small">
                Save
              </button>
            </form>
          ) : (
            <h1>{title}</h1>
          )}
          {session && !renaming && (
            <>
              <button type="button" class="icon-button" aria-label="Rename conversation" onClick={() => setRenaming(true)}>
                <Icon name="edit" />
              </button>
              <button type="button" class="icon-button" aria-label="Delete conversation" onClick={() => void remove()}>
                <Icon name="trash" />
              </button>
            </>
          )}
        </div>

        {loadError != null &&
          (isApiError(loadError, 'not_found') ? (
            <div class="ask-banner">
              <ErrorView
                error={loadError}
                title="This conversation isn't here"
                detail="It may have been deleted or expired, or it was started in another browser. Conversations only open in the browser that started them."
              />
            </div>
          ) : (
            <div class="ask-banner">
              <ErrorView error={loadError} title="Couldn't open the conversation" />
            </div>
          ))}

        <div class="messages" aria-live="polite" aria-busy={busy}>
          {loadingSession && <Loading label="Opening the conversation…" />}
          {!loadingSession && !chat.messages.length && !loadError && (
            <EmptyAsk info={askInfo} onPick={(q) => void send(q)} disabled={busy} />
          )}
          {chat.messages.map((message) =>
            message.role === 'user' ? (
              <div class="message message-user" key={message.id}>
                {message.content}
              </div>
            ) : (
              <AssistantMessage
                key={message.id}
                message={message}
                queue={message === unfinished ? chat.queue : null}
                reconnecting={message === unfinished ? reconnecting : null}
              />
            ),
          )}
        </div>

        {banner && (
          <div class="ask-banner" role="alert">
            <div class="state state-error">
              <Icon name="alert" />
              <div>
                <p>{banner}</p>
              </div>
              <button type="button" class="icon-button" aria-label="Dismiss" onClick={() => setBanner(null)}>
                <Icon name="close" />
              </button>
            </div>
          </div>
        )}

        <div class="composer">
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void send(text);
            }}
          >
            {documents.length > 0 && (
              <ul class="attachments" aria-label="Documents in this conversation">
                {documents.map((doc) => (
                  <li class="attachment" key={doc.id}>
                    <Icon name="doc" size={16} />
                    <span>{doc.title}</span>
                    {doc.state === 'processing' && <span class="muted">reading…</span>}
                    {doc.state === 'failed' && <span class="badge badge-bad">{doc.error ?? 'failed'}</span>}
                    <button
                      type="button"
                      class="icon-button"
                      aria-label={`Remove ${doc.title}`}
                      onClick={() => void removeDocument(doc)}
                    >
                      <Icon name="close" size={16} />
                    </button>
                  </li>
                ))}
              </ul>
            )}
            <label class="visually-hidden" for="ask-input">
              Your question
            </label>
            <textarea
              id="ask-input"
              ref={textRef}
              rows={1}
              value={text}
              placeholder="Ask about first aid, water, food, repairs, places…"
              enterkeyhint="send"
              maxLength={8000}
              onInput={(e) => {
                const el = e.currentTarget;
                setText(el.value);
                el.style.height = 'auto';
                el.style.height = `${Math.min(el.scrollHeight, 200)}px`;
              }}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && window.matchMedia('(pointer: fine)').matches) {
                  e.preventDefault();
                  void send(text);
                }
              }}
            />
            <div class="composer-row">
              {askInfo?.uploads.allowed && (
                <>
                  <input
                    ref={fileRef}
                    type="file"
                    hidden
                    id="ask-file"
                    accept={askInfo.uploads.media_types.join(',')}
                    multiple
                    onChange={(e) => void upload(e.currentTarget.files)}
                  />
                  <button
                    type="button"
                    class="icon-button"
                    aria-label="Add a document"
                    title={`Add a document (up to ${formatBytes(askInfo.uploads.max_bytes)})`}
                    disabled={documents.length >= askInfo.uploads.max_files}
                    onClick={() => fileRef.current?.click()}
                  >
                    <Icon name="attach" />
                  </button>
                </>
              )}
              {canThink && (
                <label class="toggle">
                  <input type="checkbox" checked={think} onChange={(e) => setThink(e.currentTarget.checked)} />
                  Think first
                </label>
              )}
              <span class="spacer" />
              {busy && session ? (
                <button type="button" class="button button-secondary" onClick={() => void stop()} disabled={stopping}>
                  <Icon name="stop" size={18} /> {stopping ? 'Stopping…' : 'Stop'}
                </button>
              ) : (
                <button type="submit" class="button" disabled={!text.trim() || busy}>
                  <Icon name="send" size={18} /> Ask
                </button>
              )}
            </div>
          </form>
          <p class="composer-note">
            <Icon name="alert" size={14} /> {DISCLAIMER}
          </p>
        </div>
      </div>
      <FirstUseNotice />
    </div>
  );
}

function SessionList({
  list,
  loading,
  error,
  current,
  onPick,
}: {
  list: { id: string; title: string; state: string; preview?: string | null; updated_at: string }[];
  loading: boolean;
  error: unknown;
  current: string;
  onPick: () => void;
}) {
  const now = useNow();
  if (loading && !list.length) return <Loading label="Loading conversations…" />;
  if (error) return <p class="muted small">{errorText(error)}</p>;
  if (!list.length) return <p class="muted small">No conversations yet.</p>;
  return (
    <ul class="list">
      {list.map((s) => (
        <li key={s.id}>
          <a
            class="list-item"
            href={`#/ask?session=${encodeURIComponent(s.id)}`}
            aria-current={s.id === current ? 'true' : undefined}
            onClick={onPick}
          >
            <span class="list-body">
              <span class="list-title">{s.title}</span>
              {s.preview && <span class="list-meta list-sub">{s.preview}</span>}
              <span class="list-meta list-sub">
                {s.state === 'idle' ? formatRelative(s.updated_at, now) : s.state === 'queued' ? 'Waiting…' : 'Answering…'}
              </span>
            </span>
          </a>
        </li>
      ))}
    </ul>
  );
}

function EmptyAsk({ info, onPick, disabled }: { info: AskInfo | undefined; onPick: (q: string) => void; disabled: boolean }) {
  const tools = info?.tools.filter((t) => t.available) ?? [];
  return (
    <div class="ask-empty">
      <Icon name="spark" size={36} />
      <h2>Ask the stockpile</h2>
      <p class="muted">
        {info?.model ? `${info.model.title} runs on the Snug Harbor Mac, so it works without the internet.` : ''}{' '}
        {tools.length > 0 && 'It can look things up in the library and on the map and will show its sources.'}
      </p>
      <div class="chips">
        {SUGGESTIONS.map((q) => (
          <button key={q} type="button" class="chip" disabled={disabled} onClick={() => onPick(q)}>
            {q}
          </button>
        ))}
      </div>
    </div>
  );
}

function noticeSeen(): boolean {
  try {
    return localStorage.getItem(NOTICE_KEY) === '1';
  } catch {
    return false;
  }
}

/** Shown the first time someone opens Ask in this browser. */
function FirstUseNotice() {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    if (!noticeSeen()) ref.current?.showModal();
  }, []);
  const accept = () => {
    try {
      localStorage.setItem(NOTICE_KEY, '1');
    } catch {
      // Private browsing: show it again next time.
    }
    ref.current?.close();
  };
  return (
    <dialog ref={ref} class="ask-notice" aria-labelledby="ask-notice-title" onCancel={accept}>
      <h2 id="ask-notice-title">Before you ask</h2>
      <p>
        <strong>This is not medical advice.</strong> The assistant is a small AI model running on the Snug Harbor Mac. It can
        be wrong and can make things up, including doses and dosages of medicines.
      </p>
      <p>
        Check anything that matters against the stocked references it links to, and ask a doctor, pharmacist or other
        professional whenever you can. In an emergency, call for help if you can reach anyone.
      </p>
      <div class="ask-notice-actions">
        <button type="button" class="button" onClick={accept}>
          I understand
        </button>
      </div>
    </dialog>
  );
}

function stateText(message: Message): string | null {
  if (message.state === 'stopped') return 'Stopped';
  if (message.state === 'failed') return problemMessage(message.error);
  return null;
}

function AssistantMessage({
  message,
  queue,
  reconnecting,
}: {
  message: Message;
  queue: { position: number; depth: number } | null;
  reconnecting: number | null;
}) {
  const html = useMemo(() => renderMarkdown(message.content, message.citations), [message.content, message.citations]);
  const finished = isFinished(message);
  const note = stateText(message);
  return (
    <article class="message message-assistant" aria-busy={!finished}>
      {message.state === 'queued' && (
        <p class="muted">
          {queue && queue.position > 0
            ? `Waiting in line: ${queue.position} of ${queue.depth}`
            : 'Waiting for the model…'}
        </p>
      )}
      {message.thinking && (
        <details class="thinking">
          <summary>{finished || message.content ? 'Thoughts' : 'Thinking…'}</summary>
          <p>{message.thinking}</p>
        </details>
      )}
      {message.tool_calls.length > 0 && <ToolCalls calls={message.tool_calls} />}
      {message.content && <div class="prose" dangerouslySetInnerHTML={{ __html: html }} />}
      {!finished && message.state !== 'queued' && <span class="cursor" aria-hidden="true" />}
      {message.citations.length > 0 && <Citations citations={message.citations} />}
      {(note || reconnecting || message.model) && (
        <div class="message-foot">
          {note && (
            <span class={message.state === 'failed' ? 'badge badge-bad' : 'badge badge-warn'}>{note}</span>
          )}
          {reconnecting != null && <span>Reconnecting… (try {reconnecting})</span>}
          {finished && message.model && <span>{message.model}</span>}
        </div>
      )}
    </article>
  );
}

function ToolCalls({ calls }: { calls: ToolCall[] }) {
  const running = calls.some((c) => c.state === 'running');
  return (
    <details class="tools" open={running}>
      <summary>
        {running ? 'Looking things up…' : `Looked things up ${pluralize(calls.length, 'time')}`}
      </summary>
      <ul>
        {calls.map((call) => (
          <li key={call.id}>
            <Icon name={call.state === 'running' ? 'clock' : call.state === 'ok' ? 'check' : 'alert'} size={16} />
            <span>
              {TOOL_TEXT[call.name as ToolName] ?? call.name}
              {call.summary ? `: ${call.summary}` : ''}
              {call.state === 'error' && call.error ? ` (${call.error})` : ''}
            </span>
          </li>
        ))}
      </ul>
    </details>
  );
}

function Citations({ citations }: { citations: Citation[] }) {
  return (
    <ol class="citations" aria-label="Sources">
      {citations.map((c) => {
        const link = citationHref(c);
        const external = !link.startsWith('#');
        return (
          <li key={c.n} id={`cite-${c.n}`}>
            <span class="n">[{c.n}]</span>
            <span>
              <a href={link} {...(external ? { target: '_blank', rel: 'noopener' } : {})}>
                {c.title}
              </a>
              {c.source_title && <span class="muted"> · {c.source_title}</span>}
              {c.page != null && <span class="muted"> · page {c.page}</span>}
            </span>
          </li>
        );
      })}
    </ol>
  );
}
