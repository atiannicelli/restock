import type { ComponentType } from 'preact';
import { useEffect, useRef, useState } from 'preact/hooks';
import { Icon, type IconName } from './components/Icon';
import { ErrorView, Loading } from './components/States';
import { href, navigate, useRoute, type Route } from './router';
import { StatusProvider, useStatus } from './status';
import { Home } from './pages/Home';
import { SearchPage } from './pages/Search';
import { Library } from './pages/Library';
import { Reader } from './pages/Reader';
import { Files } from './pages/Files';
import { Sources } from './pages/Sources';
import { Learn } from './pages/Learn';
import { Media } from './pages/Media';
import { Photos } from './pages/Photos';
import { ComingLater, NotFound } from './pages/Other';
import type { Status } from './api/types';

export interface PageProps {
  route: Route;
}

type Loader = () => Promise<{ default: ComponentType<PageProps> }>;

/** Loads a page's code on first use, so phones don't download the map engine just to read the home page. */
function lazyPage(load: Loader): ComponentType<PageProps> {
  let loaded: ComponentType<PageProps> | undefined;
  let pending: Promise<void> | undefined;
  return function LazyPage(props: PageProps) {
    const [, setReady] = useState(0);
    const [error, setError] = useState<unknown>();
    useEffect(() => {
      if (loaded) return;
      pending ??= load().then((m) => {
        loaded = m.default;
      });
      pending.then(
        () => setReady((n) => n + 1),
        (err: unknown) => {
          pending = undefined;
          setError(err);
        },
      );
    }, []);
    if (loaded) {
      const Page = loaded;
      return <Page {...props} />;
    }
    if (error) {
      return (
        <div class="main">
          <ErrorView error={error} title="This page didn't load" retry={() => location.reload()} />
        </div>
      );
    }
    return (
      <div class="main">
        <Loading />
      </div>
    );
  };
}

const Maps = lazyPage(() => import('./pages/Maps'));
const Ask = lazyPage(() => import('./pages/Ask'));

interface NavItem {
  path: string;
  label: string;
  icon: IconName;
  wideOnly?: boolean;
}

const NAV: NavItem[] = [
  { path: '/', label: 'Home', icon: 'home' },
  { path: '/library', label: 'Library', icon: 'library' },
  { path: '/maps', label: 'Maps', icon: 'map' },
  { path: '/ask', label: 'Ask', icon: 'ask' },
  { path: '/files', label: 'Files', icon: 'files', wideOnly: true },
  { path: '/sources', label: 'Sources', icon: 'sources' },
];

/** Pages that fill the screen instead of sitting in the centred column. */
const FULL_BLEED = new Set(['/maps', '/ask', '/library/read']);

function isCurrent(item: NavItem, path: string): boolean {
  if (item.path === '/') return path === '/' || path === '/search';
  return path === item.path || path.startsWith(`${item.path}/`);
}

const CONNECTIVITY: Record<Status['connectivity']['state'], { text: string; icon: IconName }> = {
  online: { text: 'Internet up', icon: 'wifi' },
  degraded: { text: 'Internet patchy', icon: 'wifi' },
  captive: { text: 'Wi-Fi sign-in needed', icon: 'wifi' },
  offline: { text: 'Internet down', icon: 'wifiOff' },
  no_network: { text: 'No network', icon: 'wifiOff' },
};

function Connection() {
  const { status, unreachable } = useStatus();
  if (unreachable) {
    return (
      <span class="connection" data-state="offline" role="status">
        <Icon name="wifiOff" size={16} />
        <span class="connection-text">Mac unreachable</span>
        <span class="visually-hidden">Can't reach the Snug Harbor Mac</span>
      </span>
    );
  }
  if (!status) return null;
  const c = CONNECTIVITY[status.connectivity.state];
  return (
    <span class="connection" data-state={status.connectivity.state} title={c.text}>
      <Icon name={c.icon} size={16} />
      <span class="connection-text">{c.text}</span>
    </span>
  );
}

function HeaderSearch({ route }: { route: Route }) {
  const [q, setQ] = useState(route.path === '/search' ? (route.params.get('q') ?? '') : '');
  useEffect(() => {
    if (route.path === '/search') setQ(route.params.get('q') ?? '');
  }, [route]);
  return (
    <form
      class="header-search"
      role="search"
      onSubmit={(e) => {
        e.preventDefault();
        if (q.trim()) navigate('/search', { q: q.trim() });
      }}
    >
      <label class="search-field">
        <span class="visually-hidden">Search everything</span>
        <Icon name="search" size={18} />
        <input
          type="search"
          name="q"
          placeholder="Search everything"
          autocomplete="off"
          enterKeyHint="search"
          value={q}
          onInput={(e) => setQ(e.currentTarget.value)}
        />
      </label>
    </form>
  );
}

function Page({ route }: { route: Route }) {
  const path = route.path.replace(/\/+$/, '') || '/';
  switch (path) {
    case '/':
      return <Home route={route} />;
    case '/search':
      return <SearchPage route={route} />;
    case '/library':
      return <Library route={route} />;
    case '/library/read':
      return <Reader route={route} />;
    case '/maps':
      return <Maps route={route} />;
    case '/ask':
      return <Ask route={route} />;
    case '/files':
      return <Files route={route} />;
    case '/sources':
      return <Sources route={route} />;
    case '/media':
      return <Media route={route} />;
    case '/photos':
      return <Photos route={route} />;
    case '/learn':
      return <Learn route={route} />;
    case '/apps':
    case '/tools':
      return <ComingLater route={route} />;
    default:
      return <NotFound route={route} />;
  }
}

function Shell() {
  const route = useRoute();
  const { status } = useStatus();
  const mainRef = useRef<HTMLElement>(null);
  const lastPath = useRef(route.path);

  useEffect(() => {
    if (lastPath.current === route.path) return;
    lastPath.current = route.path;
    window.scrollTo(0, 0);
    const heading = mainRef.current?.querySelector<HTMLElement>('h1');
    const target = heading ?? mainRef.current;
    if (target) {
      if (!target.hasAttribute('tabindex')) target.setAttribute('tabindex', '-1');
      target.focus({ preventScroll: true });
    }
  }, [route.path]);

  const full = FULL_BLEED.has(route.path);
  return (
    <div class="app">
      <a class="skip-link" href="#main" onClick={(e) => {
        e.preventDefault();
        mainRef.current?.focus();
      }}>
        Skip to content
      </a>
      <header class="header">
        <a class="brand" href={href('/')} aria-label="Snug Harbor home">
          <span class="brand-mark" aria-hidden="true">
            <Icon name="download" size={18} />
          </span>
          <span class="brand-name">{status?.name ?? 'Snug Harbor'}</span>
        </a>
        <nav class="nav" aria-label="Sections">
          {NAV.map((item) => (
            <a
              key={item.path}
              href={href(item.path)}
              aria-current={isCurrent(item, route.path) ? 'page' : undefined}
              class={item.wideOnly ? 'wide-only' : undefined}
            >
              <Icon name={item.icon} />
              <span>{item.label}</span>
            </a>
          ))}
        </nav>
        <HeaderSearch route={route} />
        <Connection />
      </header>
      <main id="main" ref={mainRef} tabIndex={-1} class={full ? 'main main-full' : 'main'}>
        <Page route={route} />
      </main>
      {!full && (
        <footer class="footer">
          Snug Harbor{status ? ` ${status.version}` : ''}. Everything here is served by the Mac on your network and works
          without the internet.
        </footer>
      )}
    </div>
  );
}

export function App() {
  return (
    <StatusProvider>
      <Shell />
    </StatusProvider>
  );
}
