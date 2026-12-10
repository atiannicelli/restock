import type { Category, Freshness, UnavailableReason } from '../api/types';

const locale = typeof navigator !== 'undefined' ? navigator.language : 'en-US';

/** Decimal units, matching how macOS Finder reports sizes. */
export function formatBytes(bytes: number, lang: string = locale): string {
  const units = ['byte', 'kilobyte', 'megabyte', 'gigabyte', 'terabyte', 'petabyte'] as const;
  let value = Math.max(0, bytes);
  let i = 0;
  while (value >= 1000 && i < units.length - 1) {
    value /= 1000;
    i++;
  }
  return new Intl.NumberFormat(lang, {
    style: 'unit',
    unit: units[i],
    unitDisplay: i === 0 ? 'long' : 'short',
    maximumFractionDigits: i === 0 || value >= 100 ? 0 : 1,
  }).format(value);
}

export function formatNumber(n: number, lang: string = locale): string {
  return new Intl.NumberFormat(lang).format(n);
}

const RELATIVE_STEPS: [Intl.RelativeTimeFormatUnit, number][] = [
  ['second', 60],
  ['minute', 60],
  ['hour', 24],
  ['day', 7],
  ['week', 4.348],
  ['month', 12],
  ['year', Infinity],
];

export function formatRelative(iso: string | null | undefined, now: number = Date.now(), lang: string = locale): string {
  if (!iso) return 'never';
  const then = Date.parse(iso);
  if (Number.isNaN(then)) return 'unknown';
  let delta = (then - now) / 1000;
  if (Math.abs(delta) < 45) return 'just now';
  const rtf = new Intl.RelativeTimeFormat(lang, { numeric: 'auto' });
  for (const [unit, size] of RELATIVE_STEPS) {
    if (Math.abs(delta) < size) return rtf.format(Math.round(delta), unit);
    delta /= size;
  }
  return rtf.format(Math.round(delta), 'year');
}

export function formatDateTime(iso: string | null | undefined, lang: string = locale, timeZone?: string): string {
  if (!iso) return '—';
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '—';
  return new Intl.DateTimeFormat(lang, { dateStyle: 'medium', timeStyle: 'short', timeZone }).format(date);
}

export function formatDate(iso: string | null | undefined, lang: string = locale): string {
  if (!iso) return '—';
  const date = new Date(iso.length === 10 ? `${iso}T00:00:00Z` : iso);
  if (Number.isNaN(date.getTime())) return '—';
  return new Intl.DateTimeFormat(lang, { dateStyle: 'medium', timeZone: iso.length === 10 ? 'UTC' : undefined }).format(date);
}

const IMPERIAL_REGIONS = new Set(['US', 'LR', 'MM', 'GB']);

export function usesImperial(lang: string = locale): boolean {
  try {
    const region = new Intl.Locale(lang).maximize().region;
    return region !== undefined && IMPERIAL_REGIONS.has(region);
  } catch {
    return false;
  }
}

export function formatDistance(meters: number, lang: string = locale): string {
  const nf = (unit: string, value: number, digits: number) =>
    new Intl.NumberFormat(lang, { style: 'unit', unit, unitDisplay: 'short', maximumFractionDigits: digits }).format(value);
  if (usesImperial(lang)) {
    const feet = meters * 3.28084;
    if (feet < 1000) return nf('foot', Math.round(feet / 10) * 10, 0);
    const miles = meters / 1609.344;
    return nf('mile', miles, miles < 10 ? 1 : 0);
  }
  if (meters < 1000) return nf('meter', Math.round(meters / 10) * 10, 0);
  const km = meters / 1000;
  return nf('kilometer', km, km < 10 ? 1 : 0);
}

const COMPASS = ['N', 'NE', 'E', 'SE', 'S', 'SW', 'W', 'NW'] as const;
const COMPASS_WORDS: Record<(typeof COMPASS)[number], string> = {
  N: 'north',
  NE: 'northeast',
  E: 'east',
  SE: 'southeast',
  S: 'south',
  SW: 'southwest',
  W: 'west',
  NW: 'northwest',
};

export function compassPoint(bearing: number): (typeof COMPASS)[number] {
  const normalized = ((bearing % 360) + 360) % 360;
  return COMPASS[Math.round(normalized / 45) % 8]!;
}

export function compassWord(bearing: number): string {
  return COMPASS_WORDS[compassPoint(bearing)];
}

export function languageName(tag: string, lang: string = locale): string {
  try {
    return new Intl.DisplayNames([lang], { type: 'language' }).of(tag) ?? tag;
  } catch {
    return tag;
  }
}

export function regionName(code: string, lang: string = locale): string {
  try {
    return new Intl.DisplayNames([lang], { type: 'region' }).of(code.toUpperCase()) ?? code;
  } catch {
    return code;
  }
}

export const CATEGORY_TITLES: Record<Category, string> = {
  reference: 'Reference',
  medical: 'Medical',
  survival: 'Survival',
  'food-agriculture': 'Food and farming',
  'repair-diy': 'Repair and DIY',
  education: 'Education',
  books: 'Books',
  computing: 'Computing',
  communications: 'Communications',
  language: 'Language',
  maps: 'Maps',
  ai: 'AI',
  media: 'Media',
  apps: 'Apps',
  runtime: 'Runtime',
};

export const CATEGORY_ORDER: Category[] = [
  'medical',
  'survival',
  'food-agriculture',
  'repair-diy',
  'reference',
  'education',
  'books',
  'language',
  'communications',
  'computing',
  'maps',
  'ai',
  'media',
  'apps',
  'runtime',
];

export function categoryTitle(category: string): string {
  return CATEGORY_TITLES[category as Category] ?? category;
}

export const FRESHNESS_TITLES: Record<Freshness, string> = {
  fresh: 'Up to date',
  due: 'Check due',
  overdue: 'Overdue',
  unknown: 'Not checked',
};

const REASONS: Record<NonNullable<UnavailableReason>, string> = {
  not_stocked: 'Nothing is stocked for this yet.',
  coming_later: 'Coming in a later version.',
  service_down: 'Its service isn’t running right now.',
  volume_offline: 'The drive it’s stored on isn’t connected.',
  no_search_index: 'Maps are stocked, but not the search index.',
  no_address_index: 'The search index has no addresses.',
  no_model: 'No AI model is stocked.',
  no_tools_model: 'No stocked AI model can look things up.',
  waiting_for_login: 'Photos starts when the admin logs in to the Mac.',
};

export function reasonText(reason: UnavailableReason | string | null | undefined): string {
  if (!reason) return 'Not available.';
  return REASONS[reason as NonNullable<UnavailableReason>] ?? 'Not available.';
}

export function pluralize(n: number, one: string, many: string = `${one}s`): string {
  return `${formatNumber(n)} ${n === 1 ? one : many}`;
}
