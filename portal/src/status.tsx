import { createContext, type ComponentChildren } from 'preact';
import { useCallback, useContext, useEffect, useMemo, useRef, useState } from 'preact/hooks';
import { api, isAbort } from './api/client';
import type { Section, SectionId, Status } from './api/types';

export interface StatusState {
  status: Status | undefined;
  sections: Section[] | undefined;
  error: unknown;
  /** True when the last poll failed, so the Mac may be unreachable. */
  unreachable: boolean;
  reload: () => void;
  section: (id: SectionId) => Section | undefined;
}

const POLL_MS = 30_000;

const StatusContext = createContext<StatusState>({
  status: undefined,
  sections: undefined,
  error: undefined,
  unreachable: false,
  reload: () => {},
  section: () => undefined,
});

export function StatusProvider({ children }: { children: ComponentChildren }) {
  const [status, setStatus] = useState<Status>();
  const [sections, setSections] = useState<Section[]>();
  const [error, setError] = useState<unknown>();
  const [nonce, setNonce] = useState(0);
  const controllerRef = useRef<AbortController | undefined>(undefined);

  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    let stopped = false;
    const poll = async () => {
      controllerRef.current?.abort();
      const controller = new AbortController();
      controllerRef.current = controller;
      try {
        const [nextStatus, nextSections] = await Promise.all([
          api.status(controller.signal),
          api.sections(controller.signal),
        ]);
        if (stopped) return;
        setStatus(nextStatus);
        setSections(nextSections.sections);
        setError(undefined);
      } catch (err) {
        if (!stopped && !isAbort(err)) setError(err);
      }
      if (!stopped && document.visibilityState !== 'hidden') timer = setTimeout(poll, POLL_MS);
    };
    const onVisible = () => {
      if (document.visibilityState === 'visible') {
        clearTimeout(timer);
        void poll();
      }
    };
    void poll();
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      stopped = true;
      clearTimeout(timer);
      controllerRef.current?.abort();
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [nonce]);

  const reload = useCallback(() => setNonce((n) => n + 1), []);
  const value = useMemo<StatusState>(
    () => ({
      status,
      sections,
      error,
      unreachable: error !== undefined,
      reload,
      section: (id) => sections?.find((s) => s.id === id),
    }),
    [status, sections, error, reload],
  );
  return <StatusContext.Provider value={value}>{children}</StatusContext.Provider>;
}

export function useStatus(): StatusState {
  return useContext(StatusContext);
}
