import { useState } from 'preact/hooks';
import type { Section, SectionId, Status } from '../api/types';
import type { PageProps } from '../app';
import { Icon, type IconName } from '../components/Icon';
import { QrCode } from '../components/QrCode';
import { ErrorView, Loading } from '../components/States';
import { formatBytes, formatDateTime, formatNumber, formatRelative, pluralize, reasonText } from '../lib/format';
import { useDocumentTitle, useNow } from '../lib/hooks';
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

type Issue = Status['seaworthy']['issues'][number];

/** What the last offline check flagged and what it affects. Only titles and impacts reach the portal; the fixing is done on the Mac. */
export function Attention({ issues, count }: { issues: Issue[]; count: number }) {
  const more = count - issues.length;
  return (
    <div class="attention">
      <h2 class="attention-title">Needs attention</h2>
      <ul class="attention-list">
        {issues.map((issue, i) => (
          <li key={`${i}-${issue.title}`} class="attention-item" data-result={issue.result}>
            <span class="attention-head">
              <span class={`badge ${issue.result === 'fail' ? 'badge-bad' : 'badge-warn'}`}>
                <Icon name="alert" size={14} />
                {issue.result === 'fail' ? 'Needs fixing' : 'Worth a look'}
              </span>
              <strong>{issue.title}</strong>
            </span>
            {issue.impact !== '' && <p class="attention-impact">{issue.impact}</p>}
          </li>
        ))}
      </ul>
      {more > 0 && <p class="attention-more small">and {pluralize(more, 'more check')}</p>}
    </div>
  );
}

function Hero({ status }: { status: Status }) {
  const now = useNow();
  const { state } = status.connectivity;
  const online = state === 'online' || state === 'degraded';
  const seaworthy = status.seaworthy;
  let ready: { icon: IconName; text: string };
  switch (seaworthy.result) {
    case 'passed':
      ready = {
        icon: 'check',
        text: `Offline-ready. The last ${seaworthy.level === 'offline_drill' ? 'offline drill' : 'offline check'} passed ${formatRelative(seaworthy.finished_at, now)}.`,
      };
      break;
    case 'warned':
      ready = {
        icon: 'alert',
        text: 'Mostly offline-ready. The last offline check found something to look at. To sort it out, open the Snug Harbor app on the Mac.',
      };
      break;
    case 'failed':
      ready = {
        icon: 'alert',
        text: 'Not offline-ready yet. The last offline check failed. To fix this, open the Snug Harbor app on the Mac.',
      };
      break;
    default:
      ready = { icon: 'clock', text: "The offline check hasn't run yet." };
  }
  const attention = (seaworthy.result === 'warned' || seaworthy.result === 'failed') && seaworthy.issues.length > 0;
  return (
    <section class="hero" data-state={state} aria-labelledby="hero-title">
      <span class="hero-icon">
        <Icon name={online ? 'wifi' : 'wifiOff'} size={26} />
      </span>
      <div>
        <h1 id="hero-title">{online ? 'The internet is up' : 'The internet is down'}</h1>
        <p>
          {online
            ? 'Everything here is also stowed on this Mac, so it keeps working if the internet goes down.'
            : `Since ${formatDateTime(status.connectivity.since)}. Everything below still works from this Mac.`}
        </p>
        <p class="ready-line">
          <Icon name={ready.icon} size={18} />
          {ready.text}
        </p>
        {attention && <Attention issues={seaworthy.issues} count={seaworthy.issue_count} />}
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
  const body = (
    <>
      <Icon name={info.icon} size={26} />
      <span class="tile-title">{section.title}</span>
      <span class="muted small">{info.blurb}</span>
      <span class="small">
        {section.available ? (
          section.id === 'sources' ? (
            pluralize(section.item_count, 'stowed item')
          ) : section.id === 'ask' || section.id === 'media' || section.id === 'photos' ? (
            'Ready'
          ) : (
            pluralize(section.item_count, 'item')
          )
        ) : (
          <span class={section.reason === 'coming_later' ? 'badge' : 'badge badge-warn'}>
            {section.reason === 'coming_later' ? 'Coming later' : reasonText(section.reason)}
          </span>
        )}
      </span>
    </>
  );
  if (!section.available && section.reason === 'coming_later') {
    return (
      <div class="tile" aria-disabled="true">
        {body}
      </div>
    );
  }
  return (
    <a class="tile" href={appLink(section.path)}>
      {body}
    </a>
  );
}

function Stores({ status }: { status: Status }) {
  const now = useNow();
  const { stores } = status;
  const total = Math.max(1, stores.fresh + stores.due + stores.overdue);
  const parts = [
    { key: 'fresh', label: 'Up to date', n: stores.fresh },
    { key: 'due', label: 'Check due', n: stores.due },
    { key: 'overdue', label: 'Overdue', n: stores.overdue },
  ] as const;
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
        <div class="stat">
          <dt>Last resupply</dt>
          <dd>{status.last_resupply_at ? formatRelative(status.last_resupply_at, now) : 'Never'}</dd>
        </div>
        <div class="stat">
          <dt>Next resupply</dt>
          <dd>{status.next_resupply_at ? formatRelative(status.next_resupply_at, now) : 'Not scheduled'}</dd>
        </div>
      </dl>
      <div class="freshness-bar" role="img" aria-label={parts.map((p) => `${p.n} ${p.label.toLowerCase()}`).join(', ')}>
        {parts.map((p) =>
          p.n > 0 ? <span key={p.key} class={`fresh-${p.key}`} style={{ width: `${(p.n / total) * 100}%` }} /> : null,
        )}
      </div>
      <ul class="legend">
        {parts.map((p) => (
          <li key={p.key}>
            <span class={`swatch fresh-${p.key}`} aria-hidden="true" />
            {p.label}: {formatNumber(p.n)}
          </li>
        ))}
      </ul>
      {(stores.updating > 0 || stores.offline > 0) && (
        <p class="small muted section-note">
          {stores.updating > 0 && `${pluralize(stores.updating, 'item')} resupplying now. `}
          {stores.offline > 0 && `${pluralize(stores.offline, 'item')} on a drive that isn't connected.`}
        </p>
      )}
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
  const sorted = [...sections].sort((a, b) => ORDER.indexOf(a.id) - ORDER.indexOf(b.id));
  const later = sorted.filter((s) => s.reason === 'coming_later');
  const now = sorted.filter((s) => s.reason !== 'coming_later');
  return (
    <>
      {error !== undefined && <ErrorView error={error} retry={reload} title="Lost touch with the Mac" />}
      <Hero status={status} />
      <HomeSearch />
      <section class="section" aria-labelledby="sections-title">
        <h2 id="sections-title">What's stowed</h2>
        <div class="tiles">
          {now.map((s) => (
            <SectionTile key={s.id} section={s} />
          ))}
        </div>
        {later.length > 0 && (
          <>
            <h3 class="section-sub muted">Coming later</h3>
            <div class="tiles">
              {later.map((s) => (
                <SectionTile key={s.id} section={s} />
              ))}
            </div>
          </>
        )}
      </section>
      <Stores status={status} />
      <Share status={status} />
      <p class="small muted section">
        {status.hostname} · {status.timezone}
        {status.manifest_version ? ` · manifest ${status.manifest_version}` : ''}
      </p>
    </>
  );
}
