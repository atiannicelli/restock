import { useState } from 'preact/hooks';
import type { Section, SectionId, Status } from '../api/types';
import type { PageProps } from '../app';
import { Icon, type IconName } from '../components/Icon';
import { QrCode } from '../components/QrCode';
import { ErrorView, Loading } from '../components/States';
import { formatBytes, formatDateTime, formatNumber, pluralize } from '../lib/format';
import { useDocumentTitle } from '../lib/hooks';
import { appLink, navigate } from '../router';
import { useStatus } from '../status';

const SECTION_INFO: Record<SectionId, { icon: IconName; blurb: string }> = {
  library: { icon: 'library', blurb: 'Encyclopedias, manuals and guides' },
  maps: { icon: 'map', blurb: 'Maps, places and nearest help' },
  ask: { icon: 'ask', blurb: 'Ask the local AI' },
  files: { icon: 'files', blurb: 'Textbooks and other downloads' },
  sources: { icon: 'sources', blurb: 'Publishers and licences' },
  learn: { icon: 'spark', blurb: 'Courses and exercises' },
  media: { icon: 'play', blurb: 'Films, TV, music and audiobooks' },
  photos: { icon: 'image', blurb: 'Your family’s photos and phone backups' },
  apps: { icon: 'download', blurb: 'Offline apps for phones and laptops' },
  tools: { icon: 'tool', blurb: 'Calculators and reference tools' },
};

const ORDER: SectionId[] = ['library', 'learn', 'maps', 'ask', 'files', 'media', 'photos', 'sources', 'apps', 'tools'];

function Hero({ status }: { status: Status }) {
  const { state } = status.connectivity;
  const online = state === 'online' || state === 'degraded';
  return (
    <section class="hero" data-state={state} aria-labelledby="hero-title">
      <span class="hero-icon">
        <Icon name={online ? 'wifi' : 'wifiOff'} size={26} />
      </span>
      <div>
        <h1 id="hero-title">{online ? 'The internet is up' : 'The internet is down'}</h1>
        <p>
          {online
            ? 'Everything here is stowed on this Mac, so it keeps working if the internet goes down.'
            : `Since ${formatDateTime(status.connectivity.since)}. Everything below still works from this Mac.`}
        </p>
      </div>
    </section>
  );
}

function HomeSearch() {
  const [q, setQ] = useState('');
  return (
    <form
      class="home-search search-row"
      role="search"
      onSubmit={(e) => {
        e.preventDefault();
        if (q.trim()) navigate('/search', { q: q.trim() });
      }}
    >
      <label class="search-field">
        <span class="visually-hidden">Search the library, maps and documents</span>
        <Icon name="search" size={18} />
        <input
          type="search"
          placeholder="Search the library, maps and documents"
          value={q}
          enterKeyHint="search"
          onInput={(e) => setQ(e.currentTarget.value)}
        />
      </label>
      <button class="button" type="submit">
        Search
      </button>
    </form>
  );
}

function SectionTile({ section }: { section: Section }) {
  const info = SECTION_INFO[section.id];
  const label =
    section.id === 'sources'
      ? pluralize(section.item_count, 'stowed item')
      : section.id === 'learn'
        ? pluralize(section.item_count, 'channel')
        : section.id === 'ask' || section.id === 'media' || section.id === 'photos'
          ? 'Ready'
          : pluralize(section.item_count, 'item');
  return (
    <a class="tile" href={appLink(section.path)}>
      <Icon name={info.icon} size={26} />
      <span class="tile-title">{section.title}</span>
      <span class="muted small">{info.blurb}</span>
      <span class="small">{label}</span>
    </a>
  );
}

function Stores({ status }: { status: Status }) {
  const { stores } = status;
  return (
    <section class="section card" aria-labelledby="stores-title">
      <h2 id="stores-title">Stores</h2>
      <dl class="stats">
        <div class="stat">
          <dt>Stowed items</dt>
          <dd>{formatNumber(stores.entries)}</dd>
        </div>
        <div class="stat">
          <dt>On disk</dt>
          <dd>{formatBytes(stores.bytes)}</dd>
        </div>
      </dl>
    </section>
  );
}

/** Prefers an address with an IP for the QR code, because some phones can't resolve `.local` names. */
export function qrUrl(urls: string[]): string | undefined {
  return urls.find((u) => /^https?:\/\/\d{1,3}(\.\d{1,3}){3}(:\d+)?(\/|$)/.test(u)) ?? urls[0];
}

function Share({ status }: { status: Status }) {
  const target = qrUrl(status.urls);
  return (
    <section class="section card" aria-labelledby="share-title">
      <h2 id="share-title">Open Snug Harbor on another device</h2>
      <div class="share">
        {target && <QrCode text={target} label={`QR code for ${target}`} />}
        <div>
          <p>On a phone, tablet or laptop on this Wi-Fi network, open:</p>
          <ul>
            {status.urls.map((url) => (
              <li key={url}>
                <span class="mono">{url}</span>
              </li>
            ))}
          </ul>
          <p class="small muted">If a name ending in .local doesn't open, use the number address or scan the code.</p>
        </div>
      </div>
    </section>
  );
}

export function Home(_: PageProps) {
  useDocumentTitle('');
  const { status, sections, error, reload } = useStatus();

  if (!status || !sections) {
    if (error) return <ErrorView error={error} retry={reload} title="Can't reach Snug Harbor" />;
    return <Loading />;
  }
  const available = [...sections]
    .filter((s) => s.available)
    .sort((a, b) => ORDER.indexOf(a.id) - ORDER.indexOf(b.id));
  return (
    <>
      <Hero status={status} />
      <HomeSearch />
      {available.length > 0 && (
        <section class="section" aria-labelledby="sections-title">
          <h2 id="sections-title">What's stowed</h2>
          <div class="tiles">
            {available.map((s) => (
              <SectionTile key={s.id} section={s} />
            ))}
          </div>
        </section>
      )}
      <Stores status={status} />
      <Share status={status} />
      <p class="small muted section">
        {status.hostname} · {status.timezone}
      </p>
    </>
  );
}
