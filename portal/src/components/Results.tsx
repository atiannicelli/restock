import type { Address, Division, DocumentHit, LibraryHit, PlaceSummary } from '../api/types';
import { compassWord, formatDistance, regionName } from '../lib/format';
import { sanitizeSnippet } from '../lib/markdown';
import { GROUPS } from '../map/groups';
import { GroupIcon } from '../map/icons';
import { href, readerLink } from '../router';
import { Icon } from './Icon';

export function placeLink(place: Pick<PlaceSummary, 'id'>): string {
  return href('/maps', { place: place.id });
}

export function pointLink(lat: number, lon: number, label?: string, zoom = 17): string {
  return href('/maps', { lat: lat.toFixed(6), lon: lon.toFixed(6), zoom, label });
}

export function divisionLink(division: Division): string {
  return href('/maps', { bbox: division.bbox.map((n) => n.toFixed(5)).join(','), label: division.name });
}

export function Distance({ meters, bearing }: { meters?: number | null; bearing?: number | null }) {
  if (meters == null) return null;
  return (
    <span>
      {formatDistance(meters)}
      {bearing != null && meters > 30 ? ` ${compassWord(bearing)}` : ''}
    </span>
  );
}

export function LibraryHitItem({ hit }: { hit: LibraryHit }) {
  return (
    <a class="list-item" href={readerLink(hit.url, hit.title)}>
      <Icon name="library" class="muted" />
      <span class="list-body">
        <span class="list-title">{hit.title}</span>
        <span class="list-meta"> · {hit.book_title}</span>
        {hit.snippet_html ? (
          <p class="snippet" dangerouslySetInnerHTML={{ __html: sanitizeSnippet(hit.snippet_html) }} />
        ) : (
          <p class="snippet">{hit.snippet}</p>
        )}
      </span>
    </a>
  );
}

export function PlaceItem({ place, onSelect }: { place: PlaceSummary; onSelect?: (place: PlaceSummary) => void }) {
  const body = (
    <>
      <GroupIcon group={place.group} />
      <span class="list-body">
        <span class="list-title">{place.name}</span>
        <span class="list-meta">
          {' '}
          · {place.category_title ?? (place.group ? GROUPS[place.group].title : place.category) ?? 'Place'}
        </span>
        <span class="list-meta list-sub">
          {place.address_line}
          {place.address_line && place.distance_m != null ? ' · ' : ''}
          <Distance meters={place.distance_m} bearing={place.bearing_deg} />
        </span>
      </span>
    </>
  );
  if (onSelect) {
    return (
      <button type="button" class="list-item" onClick={() => onSelect(place)}>
        {body}
      </button>
    );
  }
  return (
    <a class="list-item" href={placeLink(place)}>
      {body}
    </a>
  );
}

export function AddressItem({ address, onSelect }: { address: Address; onSelect?: (address: Address) => void }) {
  const body = (
    <>
      <Icon name="pin" class="muted group-icon" />
      <span class="list-body">
        <span class="list-title">{address.label}</span>
        <span class="list-meta list-sub">
          {[address.postcode, address.country ? regionName(address.country) : null].filter(Boolean).join(' · ')}
          {address.distance_m != null && (
            <>
              {' · '}
              <Distance meters={address.distance_m} />
            </>
          )}
        </span>
      </span>
    </>
  );
  if (onSelect) {
    return (
      <button type="button" class="list-item" onClick={() => onSelect(address)}>
        {body}
      </button>
    );
  }
  return (
    <a class="list-item" href={pointLink(address.location.lat, address.location.lon, address.label)}>
      {body}
    </a>
  );
}

const SUBTYPES: Record<string, string> = {
  country: 'Country',
  dependency: 'Dependency',
  macroregion: 'Region',
  region: 'State or province',
  macrocounty: 'County group',
  county: 'County',
  localadmin: 'Municipality',
  locality: 'Town or city',
  borough: 'Borough',
  macrohood: 'District',
  neighborhood: 'Neighbourhood',
  microhood: 'Neighbourhood',
};

export function divisionKind(subtype: string): string {
  return SUBTYPES[subtype] ?? subtype;
}

export function DivisionItem({ division, onSelect }: { division: Division; onSelect?: (division: Division) => void }) {
  const parents = division.parents.map((p) => p.name).join(', ');
  const body = (
    <>
      <Icon name="map" class="muted group-icon" />
      <span class="list-body">
        <span class="list-title">{division.name}</span>
        <span class="list-meta"> · {divisionKind(division.subtype)}</span>
        {parents && (
          <span class="list-meta list-sub">
            {parents}
          </span>
        )}
      </span>
    </>
  );
  if (onSelect) {
    return (
      <button type="button" class="list-item" onClick={() => onSelect(division)}>
        {body}
      </button>
    );
  }
  return (
    <a class="list-item" href={divisionLink(division)}>
      {body}
    </a>
  );
}

export function DocumentHitItem({ hit }: { hit: DocumentHit }) {
  return (
    <a class="list-item" href={hit.url} target="_blank" rel="noopener">
      <Icon name="doc" class="muted group-icon" />
      <span class="list-body">
        <span class="list-title">{hit.title}</span>
        {hit.page != null && <span class="list-meta"> · page {hit.page}</span>}
        <p class="snippet">{hit.snippet}</p>
      </span>
    </a>
  );
}
