import { useEffect, useRef, useState } from 'preact/hooks';
import type { PageProps } from '../app';
import { Icon } from '../components/Icon';
import { Empty } from '../components/States';
import { useDocumentTitle } from '../lib/hooks';
import { href, isLibraryContent, navigate } from '../router';

/** Only pages from the stocked library open in the reader. */
export function safeLibraryUrl(raw: string | null): string | null {
  if (!raw) return null;
  try {
    const url = new URL(raw, location.origin);
    if (url.origin !== location.origin || !isLibraryContent(url.pathname)) return null;
    return url.pathname + url.search + url.hash;
  } catch {
    return null;
  }
}

export function Reader({ route }: PageProps) {
  const url = safeLibraryUrl(route.params.get('url'));
  const [title, setTitle] = useState(route.params.get('title') ?? 'Library');
  const [src, setSrc] = useState(url);
  const frameRef = useRef<HTMLIFrameElement>(null);
  const shownRef = useRef(url);
  useDocumentTitle(title);

  useEffect(() => {
    if (url && url !== shownRef.current) {
      shownRef.current = url;
      setSrc(url);
      setTitle(route.params.get('title') ?? 'Library');
    }
  }, [url]);

  const onLoad = () => {
    const frame = frameRef.current;
    try {
      const doc = frame?.contentDocument;
      const loc = frame?.contentWindow?.location;
      if (!doc || !loc) return;
      const nextTitle = doc.title || title;
      setTitle(nextTitle);
      const current = loc.pathname + loc.search + loc.hash;
      if (isLibraryContent(loc.pathname) && current !== shownRef.current) {
        shownRef.current = current;
        navigate('/library/read', { url: current, title: nextTitle }, { replace: true });
      }
      for (const a of doc.querySelectorAll<HTMLAnchorElement>('a[href^="http"]')) {
        if (new URL(a.href).origin !== location.origin) {
          a.target = '_blank';
          a.rel = 'noopener noreferrer';
        }
      }
    } catch {
      // A page that left the library is cross-origin; leave it alone.
    }
  };

  if (!url || !src) {
    return (
      <div class="main">
        <h1>Reader</h1>
        <Empty>
          That isn't a library page. <a href={href('/library')}>Go to the library</a>.
        </Empty>
      </div>
    );
  }

  return (
    <div class="reader">
      <div class="reader-bar">
        <button
          type="button"
          class="icon-button"
          aria-label="Back"
          onClick={() => {
            if (history.length > 1) history.back();
            else navigate('/library');
          }}
        >
          <Icon name="back" />
        </button>
        <h1 tabIndex={-1}>{title}</h1>
        <a class="icon-button" href={href('/library')} aria-label="Search the library">
          <Icon name="search" />
        </a>
        <a class="icon-button" href={shownRef.current ?? src} target="_blank" rel="noopener" aria-label="Open in a new tab">
          <Icon name="external" />
        </a>
      </div>
      <iframe ref={frameRef} src={src} title={title} onLoad={onLoad} />
    </div>
  );
}
