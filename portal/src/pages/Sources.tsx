import { api } from '../api/client';
import type { Freshness, Source } from '../api/types';
import type { PageProps } from '../app';
import { Icon } from '../components/Icon';
import { Empty, ErrorView, Loading } from '../components/States';
import { CATEGORY_ORDER, categoryTitle, formatBytes, formatDate, FRESHNESS_TITLES } from '../lib/format';
import { useAsync, useDocumentTitle } from '../lib/hooks';
import { appLink } from '../router';

const FRESHNESS_BADGE: Record<Freshness, string> = {
  fresh: 'badge badge-ok',
  due: 'badge badge-warn',
  overdue: 'badge badge-bad',
  unknown: 'badge',
};

function External({ url, children }: { url: string; children: preact.ComponentChildren }) {
  return (
    <a href={url} target="_blank" rel="noopener noreferrer">
      {children}
      <Icon name="external" size={14} />
      <span class="visually-hidden"> (on the internet)</span>
    </a>
  );
}

function SourceCodeLinks({ code }: { code: NonNullable<Source['source_code']> }) {
  if (!code.archive_url) return <External url={code.url}>Download from the publisher</External>;
  return (
    <>
      <a href={code.archive_url} download>
        Download ({formatBytes(code.archive_bytes ?? 0)})
      </a>
      <span class="muted"> or </span>
      <External url={code.url}>from the publisher</External>
    </>
  );
}

function SourceCard({ source }: { source: Source }) {
  return (
    <article class="card source" aria-labelledby={`src-${source.store_id}`}>
      <h3 id={`src-${source.store_id}`}>
        {source.url ? <a href={appLink(source.url)}>{source.title}</a> : source.title}
      </h3>
      <div class="chips">
        <span class={FRESHNESS_BADGE[source.freshness]}>{FRESHNESS_TITLES[source.freshness]}</span>
        {source.state === 'offline' && <span class="badge badge-warn">Drive not connected</span>}
        {source.state === 'updating' && <span class="badge">Resupplying</span>}
      </div>
      {source.summary && <p class="small">{source.summary}</p>}
      <dl>
        {source.publisher && (
          <>
            <dt>Publisher</dt>
            <dd>{source.homepage ? <External url={source.homepage}>{source.publisher}</External> : source.publisher}</dd>
          </>
        )}
        <dt>Licence</dt>
        <dd>
          {source.licence.url ? <External url={source.licence.url}>{source.licence.name}</External> : source.licence.name}
          {source.licence.varies && <span class="muted"> (varies by record)</span>}
        </dd>
        {(source.variant_title || source.region) && (
          <>
            <dt>Edition</dt>
            <dd>{[source.variant_title, source.region].filter(Boolean).join(' · ')}</dd>
          </>
        )}
        {source.version && (
          <>
            <dt>Version</dt>
            <dd>{source.version}</dd>
          </>
        )}
        {source.source_code && (
          <>
            <dt>Source code</dt>
            <dd>
              <SourceCodeLinks code={source.source_code} />
            </dd>
          </>
        )}
        <dt>Size</dt>
        <dd>{formatBytes(source.bytes)}</dd>
        <dt>Resupplied</dt>
        <dd>{source.last_resupplied_at ? formatDate(source.last_resupplied_at) : 'Not yet'}</dd>
      </dl>
      <p class="attribution">{source.attribution}</p>
    </article>
  );
}

export function Sources(_: PageProps) {
  useDocumentTitle('Sources');
  const { data, error, reload } = useAsync((signal) => api.sources(signal), []);

  let body;
  if (error !== undefined) body = <ErrorView error={error} retry={reload} />;
  else if (!data) body = <Loading />;
  else if (data.sources.length === 0) body = <Empty>Nothing is stowed yet.</Empty>;
  else {
    const byCategory = new Map<string, Source[]>();
    for (const s of data.sources) byCategory.set(s.category, [...(byCategory.get(s.category) ?? []), s]);
    const categories = [...byCategory.keys()].sort(
      (a, b) => (CATEGORY_ORDER.indexOf(a as never) + 1 || 99) - (CATEGORY_ORDER.indexOf(b as never) + 1 || 99),
    );
    body = categories.map((category) => (
      <section key={category} class="section" aria-labelledby={`cat-${category}`}>
        <h2 id={`cat-${category}`}>{categoryTitle(category)}</h2>
        <div class="grid">
          {byCategory.get(category)!.map((s) => (
            <SourceCard key={s.store_id} source={s} />
          ))}
        </div>
      </section>
    ));
  }

  return (
    <>
      <div class="page-header">
        <h1>Sources</h1>
        <p>
          Everything here comes from open publishers. These are their names, licences and the credits they ask for.
          Links to their websites need the internet.
        </p>
        <p class="small">
          Snug Harbor itself is open source software built on other open source projects; their licences are in the{' '}
          <a href="/third-party-notices.txt" target="_blank" rel="noopener">
            third-party notices
          </a>
          .
        </p>
      </div>
      {body}
    </>
  );
}
