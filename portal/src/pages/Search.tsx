import { api } from '../api/client';
import type { SearchGroup, SearchGroupId } from '../api/types';
import type { PageProps } from '../app';
import { AddressItem, DivisionItem, DocumentHitItem, LibraryHitItem, PlaceItem } from '../components/Results';
import { Empty, ErrorView, Loading } from '../components/States';
import { formatNumber, reasonText } from '../lib/format';
import { useAsync, useDocumentTitle } from '../lib/hooks';
import { appLink } from '../router';

const GROUP_TITLES: Record<SearchGroupId, string> = {
  library: 'Library',
  places: 'Places',
  addresses: 'Addresses',
  divisions: 'Towns and regions',
  documents: 'Documents',
};

function GroupResults({ group }: { group: SearchGroup }) {
  switch (group.group) {
    case 'library':
      return (
        <ul class="list">
          {group.results.map((hit) => (
            <li key={hit.url}>
              <LibraryHitItem hit={hit} />
            </li>
          ))}
        </ul>
      );
    case 'places':
      return (
        <ul class="list">
          {group.results.map((place) => (
            <li key={place.id}>
              <PlaceItem place={place} />
            </li>
          ))}
        </ul>
      );
    case 'addresses':
      return (
        <ul class="list">
          {group.results.map((address) => (
            <li key={address.id}>
              <AddressItem address={address} />
            </li>
          ))}
        </ul>
      );
    case 'divisions':
      return (
        <ul class="list">
          {group.results.map((division) => (
            <li key={division.id}>
              <DivisionItem division={division} />
            </li>
          ))}
        </ul>
      );
    case 'documents':
      return (
        <ul class="list">
          {group.results.map((hit) => (
            <li key={`${hit.document_id}:${hit.page ?? ''}`}>
              <DocumentHitItem hit={hit} />
            </li>
          ))}
        </ul>
      );
  }
}

export function SearchPage({ route }: PageProps) {
  const q = route.params.get('q')?.trim() ?? '';
  useDocumentTitle(q ? `“${q}”` : 'Search');
  const { data, error, loading, reload } = useAsync(
    (signal) => (q ? api.search({ q, limit: 5 }, signal) : Promise.resolve(undefined)),
    [q],
  );

  const groups = data?.groups ?? [];
  const withResults = groups.filter((g) => g.available && g.results.length > 0);
  const unavailable = groups.filter((g) => !g.available && g.reason !== 'coming_later' && g.reason !== 'not_stocked');

  return (
    <>
      <div class="page-header">
        <h1>{q ? `Results for “${q}”` : 'Search'}</h1>
      </div>
      {!q && <Empty>Type in the search box to look through the library, maps and documents.</Empty>}
      {q && loading && <Loading label="Searching…" />}
      {q && error !== undefined && <ErrorView error={error} retry={reload} />}
      {q && data && !loading && (
        <div class="search-groups">
          {withResults.length === 0 && <Empty>Nothing matched “{q}”. Try a shorter or different word.</Empty>}
          {withResults.map((group) => (
            <section key={group.group} class="search-group card" aria-labelledby={`group-${group.group}`}>
              <h2 id={`group-${group.group}`}>
                {GROUP_TITLES[group.group]}
                <span class="badge">{formatNumber(group.total)}</span>
                {group.more_url && group.total > group.results.length && (
                  <a class="more" href={appLink(group.more_url)}>
                    See all<span class="visually-hidden"> {GROUP_TITLES[group.group].toLowerCase()} results</span>
                  </a>
                )}
              </h2>
              <GroupResults group={group} />
            </section>
          ))}
          {unavailable.length > 0 && (
            <p class="small muted">
              Not searched:{' '}
              {unavailable.map((g) => `${GROUP_TITLES[g.group]} (${reasonText(g.reason).replace(/\.$/, '').toLowerCase()})`).join(', ')}.
            </p>
          )}
        </div>
      )}
    </>
  );
}
