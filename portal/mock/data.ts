import type {
  AskInfo,
  Book,
  Document,
  FileEntry,
  MapSource,
  MediaInfo,
  OvertureTheme,
  Section,
  Source,
  Status,
} from '../src/api/types';
import { REGION_BBOX } from './geo.ts';

export const HOUR = 3_600_000;
export const DAY = 24 * HOUR;

export function iso(offsetMs = 0): string {
  return new Date(Date.now() + offsetMs).toISOString();
}

const CROCKFORD = '0123456789ABCDEFGHJKMNPQRSTVWXYZ';

/** A fixed ULID-shaped id: `prefix_01JDX…nn`. */
export function ulid(prefix: string, n: number): string {
  let tail = '';
  let v = n;
  for (let i = 0; i < 4; i++) {
    tail = CROCKFORD[v % 32] + tail;
    v = Math.floor(v / 32);
  }
  return `${prefix}_01JDX${'0'.repeat(17)}${tail}`;
}

export const Stores = {
  wikiMed: ulid('stk', 1),
  mdwiki: ulid('stk', 2),
  ifixit: ulid('stk', 3),
  appropedia: ulid('stk', 4),
  wikivoyage: ulid('stk', 5),
  wikiEs: ulid('stk', 6),
  zimgit: ulid('stk', 7),
  overview: ulid('stk', 8),
  region: ulid('stk', 9),
  search: ulid('stk', 10),
  qwen: ulid('stk', 11),
  nomic: ulid('stk', 12),
  openstax: ulid('stk', 13),
  army: ulid('stk', 14),
  ollama: ulid('stk', 15),
  kiwix: ulid('stk', 16),
  mapAssets: ulid('stk', 17),
};

export interface Article {
  path: string;
  title: string;
  /** Paragraphs of plain text; `[[Other]]` links to another article in the same book. */
  body: string[];
}

export interface BookFixture extends Book {
  articles: Article[];
}

const CC_BY_SA_4 = { spdx: 'CC-BY-SA-4.0', name: 'Creative Commons Attribution-ShareAlike 4.0', url: 'https://creativecommons.org/licenses/by-sa/4.0/' };

function book(
  id: string,
  stores: string,
  item: string,
  fields: Pick<Book, 'title' | 'description' | 'language' | 'category' | 'article_count' | 'bytes' | 'date' | 'full_text_search'> &
    Partial<Book>,
  articles: Article[],
): BookFixture {
  return {
    id,
    uuid: `${(hashHex(id) + '00000000').slice(0, 8)}-0000-4000-8000-${hashHex(id + 'x').padStart(12, '0').slice(0, 12)}`,
    store_id: stores,
    supply_id: item,
    url: `/library/content/${id}/`,
    icon_url: null,
    tags: [],
    state: 'ready',
    ...fields,
    articles,
  };
}

function hashHex(s: string): string {
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619) >>> 0;
  return h.toString(16).padStart(8, '0') + ((h ^ 0x5bd1e995) >>> 0).toString(16).padStart(8, '0').slice(0, 4);
}

export const BOOKS: BookFixture[] = [
  book(
    'wikipedia_en_medicine_maxi',
    Stores.wikiMed,
    'wikipedia-en-medicine',
    {
      title: 'Wikipedia: Medicine',
      description: 'The medicine-related part of English Wikipedia: diseases, drugs, anatomy and procedures.',
      language: 'en',
      category: 'medical',
      article_count: 71420,
      media_count: 46210,
      bytes: 2_140_000_000,
      date: '2026-10-01',
      full_text_search: true,
      publisher: 'Kiwix',
      licence: 'CC-BY-SA-4.0',
      attribution: 'Wikipedia contributors, CC BY-SA 4.0',
      tags: ['wikipedia', 'medicine'],
    },
    [
      {
        path: 'A/Hypothermia',
        title: 'Hypothermia',
        body: [
          'Hypothermia is defined as a body core temperature below 35.0 °C (95.0 °F) in humans. Symptoms depend on the temperature: in mild hypothermia there is shivering and mental confusion; in moderate hypothermia shivering stops and confusion increases.',
          'Treatment of mild hypothermia involves warm drinks, warm clothing and voluntary physical activity. In those with moderate hypothermia, heating blankets and warmed intravenous fluids are recommended. See also [[Frostbite]] and [[Cardiopulmonary resuscitation]].',
          'People with hypothermia should be handled gently, because rough movement can trigger dangerous heart rhythms. Remove wet clothing and insulate the person from the ground.',
        ],
      },
      {
        path: 'A/Frostbite',
        title: 'Frostbite',
        body: [
          'Frostbite is a skin injury that occurs when exposed to extreme low temperatures, causing the freezing of the skin or other tissues, commonly affecting the fingers, toes, nose, ears, cheeks and chin.',
          'Rewarming should be done in warm water at 37 to 39 °C, and only once there is no risk of refreezing. It often accompanies [[Hypothermia]].',
        ],
      },
      {
        path: 'A/Cardiopulmonary_resuscitation',
        title: 'Cardiopulmonary resuscitation',
        body: [
          'Cardiopulmonary resuscitation (CPR) is an emergency procedure consisting of chest compressions, often combined with artificial ventilation, to preserve brain function until further measures restore circulation and breathing.',
          'Compressions should be at a rate of 100 to 120 per minute and a depth of 5 to 6 cm in adults.',
        ],
      },
      {
        path: 'A/Oral_rehydration_therapy',
        title: 'Oral rehydration therapy',
        body: [
          'Oral rehydration therapy (ORT) is a type of fluid replacement used to prevent and treat dehydration, especially due to diarrhea. It involves drinking water with modest amounts of sugar and salts.',
          'A home-made solution can be prepared with one litre of clean water, six level teaspoons of sugar and half a level teaspoon of salt.',
        ],
      },
      {
        path: 'A/Burn',
        title: 'Burn',
        body: [
          'A burn is an injury to skin or other tissues caused by heat, cold, electricity, chemicals, friction or radiation. Cool the burn with cool running water for 20 minutes, and cover it with cling film or a clean, non-fluffy dressing.',
        ],
      },
    ],
  ),
  book(
    'mdwiki_en_all_maxi',
    Stores.mdwiki,
    'mdwiki-en',
    {
      title: 'MDWiki medical encyclopedia',
      description: 'About 2,000 core medical articles curated by WikiProjectMed for offline use.',
      language: 'en',
      category: 'medical',
      article_count: 2140,
      bytes: 1_210_000_000,
      date: '2026-09-14',
      full_text_search: true,
      publisher: 'WikiProjectMed',
      licence: 'CC-BY-SA-4.0',
      attribution: 'WikiProjectMed and Wikipedia contributors, CC BY-SA',
    },
    [
      {
        path: 'Hypothermia',
        title: 'Hypothermia',
        body: [
          'Hypothermia is low body temperature. In the field, rewarm the trunk first: the chest, neck, head and groin. Skin-to-skin contact under dry blankets works when nothing else is available.',
          'Do not rub the arms or legs, and do not put a person with hypothermia in a hot bath.',
        ],
      },
      {
        path: 'Snakebite',
        title: 'Snakebite',
        body: [
          'A snakebite is an injury caused by the bite of a snake. Keep the person calm and still, remove rings and watches, and keep the bitten limb at heart level. Do not cut the wound or try to suck out venom.',
        ],
      },
      {
        path: 'Dehydration',
        title: 'Dehydration',
        body: [
          'Dehydration is a deficit of total body water. Mild dehydration is treated with oral fluids; see [[Hypothermia]] for cold-weather care.',
        ],
      },
    ],
  ),
  book(
    'ifixit_en_all',
    Stores.ifixit,
    'ifixit',
    {
      title: 'iFixit repair guides',
      description: 'Step-by-step repair guides with photos for phones, computers, appliances, vehicles and tools.',
      language: 'en',
      category: 'repair-diy',
      article_count: 58210,
      bytes: 3_420_000_000,
      date: '2026-08-20',
      full_text_search: true,
      publisher: 'Kiwix',
      licence: 'CC-BY-NC-SA-3.0',
      attribution: 'iFixit and its community, CC BY-NC-SA 3.0',
    },
    [
      {
        path: 'Guide/Portable_Generator_Will_Not_Start',
        title: 'Portable generator will not start',
        body: [
          'Check the fuel first: stale petrol is the most common reason a generator will not start after storage. Drain the carburettor bowl and refill with fresh fuel.',
          'Next check the oil level. Many generators have a low-oil sensor that stops the engine from starting.',
        ],
      },
      {
        path: 'Guide/Bicycle_Chain_Replacement',
        title: 'Bicycle chain replacement',
        body: ['Use a chain tool to push out a pin, size the new chain against the old one and join it with the master link.'],
      },
    ],
  ),
  book(
    'appropedia_en_all_maxi',
    Stores.appropedia,
    'appropedia',
    {
      title: 'Appropedia',
      description: 'The sustainability wiki: appropriate technology, water, sanitation, energy, building and farming projects.',
      language: 'en',
      category: 'survival',
      article_count: 9620,
      bytes: 610_000_000,
      date: '2026-07-02',
      full_text_search: true,
      publisher: 'Appropedia Foundation',
      licence: 'CC-BY-SA-4.0',
      attribution: 'Appropedia contributors, CC BY-SA 4.0',
    },
    [
      {
        path: 'A/Solar_water_disinfection',
        title: 'Solar water disinfection',
        body: [
          'Solar water disinfection (SODIS) uses sunlight to make contaminated water safe to drink. Fill clear plastic PET bottles with water, and lay them in full sun for at least six hours, or two days when it is cloudy.',
          'SODIS does not work with very cloudy water; filter it through cloth first. See also [[Biosand filter]].',
        ],
      },
      {
        path: 'A/Biosand_filter',
        title: 'Biosand filter',
        body: ['A biosand filter is a household water filter made of layers of sand and gravel, in which a biological layer removes pathogens.'],
      },
      {
        path: 'A/Rainwater_harvesting',
        title: 'Rainwater harvesting',
        body: ['Rainwater harvesting collects and stores rain from roofs for later use. Divert the first flush of each rain away from the tank.'],
      },
    ],
  ),
  book(
    'wikivoyage_en_all_maxi',
    Stores.wikivoyage,
    'wikivoyage-en',
    {
      title: 'Wikivoyage',
      description: 'Travel guides for every country and many towns, with practical information on getting around.',
      language: 'en',
      category: 'reference',
      article_count: 32480,
      bytes: 890_000_000,
      date: '2026-10-12',
      full_text_search: true,
      publisher: 'Kiwix',
      licence: 'CC-BY-SA-4.0',
      attribution: 'Wikivoyage contributors, CC BY-SA 4.0',
    },
    [
      {
        path: 'A/Burlington_(Vermont)',
        title: 'Burlington (Vermont)',
        body: [
          'Burlington is the largest city in Vermont, on the eastern shore of Lake Champlain. The pedestrian Church Street Marketplace is the heart of downtown.',
          'The waterfront bike path runs along the lake from Oakledge Park to the Winooski River.',
        ],
      },
      { path: 'A/Vermont', title: 'Vermont', body: ['Vermont is a state in New England, known for the Green Mountains and maple syrup. Its largest city is [[Burlington (Vermont)]].'] },
    ],
  ),
  book(
    'wikipedia_es_all_nopic',
    Stores.wikiEs,
    'wikipedia-es',
    {
      title: 'Wikipedia en español',
      description: 'Toda la Wikipedia en español, sin imágenes.',
      language: 'es',
      category: 'reference',
      article_count: 1_920_000,
      bytes: 6_100_000_000,
      date: '2026-09-01',
      full_text_search: true,
      publisher: 'Kiwix',
      licence: 'CC-BY-SA-4.0',
      attribution: 'Colaboradores de Wikipedia, CC BY-SA 4.0',
    },
    [
      {
        path: 'A/Hipotermia',
        title: 'Hipotermia',
        body: ['La hipotermia es el descenso involuntario de la temperatura corporal por debajo de 35 °C. Retire la ropa mojada y abrigue el tronco primero.'],
      },
      { path: 'A/Deshidratación', title: 'Deshidratación', body: ['La deshidratación es la pérdida excesiva de agua del cuerpo. Se trata con suero de rehidratación oral.'] },
    ],
  ),
  book(
    'zimgit-water_en',
    Stores.zimgit,
    'zimgit-preparedness',
    {
      title: 'Water (preparedness guides)',
      description: 'Practical guides to finding, storing and purifying water.',
      language: 'en',
      category: 'survival',
      article_count: 42,
      bytes: 14_000_000,
      date: '2026-03-10',
      full_text_search: false,
      publisher: 'Kiwix',
      licence: 'LicenseRef-zimgit',
      attribution: 'Collected by the Kiwix zimgit project from many publishers.',
    },
    [
      {
        path: 'Boiling_water',
        title: 'Boiling water to make it safe',
        body: ['Bring water to a rolling boil for one minute, or three minutes above 2,000 metres. Let it cool and store it in clean, covered containers.'],
      },
      { path: 'Water_purification_tablets', title: 'Water purification tablets', body: ['Chlorine dioxide tablets kill bacteria and viruses within 30 minutes and most parasites within 4 hours.'] },
    ],
  ),
];

export function findArticle(url: string): { book: BookFixture; article: Article } | null {
  const m = /^\/library\/content\/([^/]+)\/(.*)$/.exec(decodeURIComponent(url.split(/[?#]/)[0]!));
  if (!m) return null;
  const book = BOOKS.find((b) => b.id === m[1]);
  if (!book) return null;
  const path = m[2] || book.articles[0]!.path;
  const article = book.articles.find((a) => a.path === path);
  return article ? { book, article } : null;
}

export function articleUrl(book: Book, article: Article): string {
  return `/library/content/${book.id}/${article.path.split('/').map(encodeURIComponent).join('/')}`;
}

function escapeHtml(text: string): string {
  return text.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]!);
}

export function articleHtml(book: BookFixture, article: Article): string {
  const depth = article.path.split('/').length - 1;
  const up = '../'.repeat(depth);
  const paragraphs = article.body
    .map((p) =>
      `<p>${escapeHtml(p).replace(/\[\[([^\]]+)\]\]/g, (_, title: string) => {
        const target = book.articles.find((a) => a.title === title);
        return target ? `<a href="${up}${target.path.split('/').map(encodeURIComponent).join('/')}">${escapeHtml(title)}</a>` : escapeHtml(title);
      })}</p>`,
    )
    .join('\n');
  return `<!doctype html>
<html lang="${book.language}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>${escapeHtml(article.title)}</title>
<style>body{font:17px/1.6 system-ui,sans-serif;max-width:42rem;margin:1.5rem auto;padding:0 1rem;color:#222}h1{font-size:1.8rem}a{color:#0b57d0}footer{color:#666;font-size:.85rem;margin-top:3rem}@media (prefers-color-scheme:dark){body{background:#151515;color:#e8e8e8}a{color:#8ab4f8}}</style>
</head><body><h1>${escapeHtml(article.title)}</h1>
${paragraphs}
<footer>${escapeHtml(book.title)} · ${escapeHtml(book.attribution ?? '')}</footer>
</body></html>`;
}

export function overtureFiles(storeId: string, themes: OvertureTheme[], sizes: Partial<Record<OvertureTheme, number>>) {
  return themes.map((theme) => ({ theme, url: `/maps/data/${storeId}/${theme}.pmtiles`, bytes: sizes[theme] ?? 0 }));
}

export const RELEASE = '2026-11-18.0';

export function mapSources(sizes: Record<string, number>): { overview: MapSource; region: MapSource } {
  const overviewThemes: OvertureTheme[] = ['base', 'transportation', 'divisions'];
  const regionThemes: OvertureTheme[] = ['base', 'buildings', 'transportation', 'divisions', 'places', 'addresses'];
  return {
    overview: {
      store_id: Stores.overview,
      supply_id: 'overture-overview',
      kind: 'overview',
      name: 'World overview',
      bbox: [-180, -85, 180, 85],
      min_zoom: 0,
      max_zoom: 6,
      release: RELEASE,
      themes: overviewThemes,
      files: overviewThemes.map((t) => ({ theme: t, url: `/maps/data/${Stores.overview}/${t}.pmtiles`, bytes: sizes[`overview/${t}`] ?? 0 })),
      state: 'ready',
      last_resupplied_at: iso(-12 * DAY),
    },
    region: {
      store_id: Stores.region,
      supply_id: 'overture-region',
      kind: 'region',
      name: 'Burlington, Vermont',
      bbox: REGION_BBOX,
      min_zoom: 0,
      max_zoom: 14,
      release: RELEASE,
      themes: regionThemes,
      files: regionThemes.map((t) => ({ theme: t, url: `/maps/data/${Stores.region}/${t}.pmtiles`, bytes: sizes[`region/${t}`] ?? 0 })),
      state: 'ready',
      last_resupplied_at: iso(-2 * DAY),
    },
  };
}

export interface MockState {
  connectivity: Status['connectivity']['state'];
  askAvailable: boolean;
  uploadsAllowed: boolean;
  mediaAvailable: boolean;
  photosReason: Section['reason'];
  /** Which offline-check result `/status` reports. */
  seaworthy: 'passed' | 'warned' | 'failed' | 'failed_no_detail' | 'never';
}

type Seaworthy = Status['seaworthy'];

const PHOTOS_LOGIN: Seaworthy['issues'][number] = {
  title: 'Photos can start without anyone logged in',
  result: 'warn',
  impact: 'After a restart or power cut, Photos stays stopped until someone logs in to the Mac, so phones can\u2019t back up in the meantime.',
};

export function seaworthy(kind: MockState['seaworthy']): Seaworthy {
  const finished_at = iso(-2 * DAY);
  switch (kind) {
    case 'passed':
      return { result: 'passed', level: 'offline_drill', finished_at, issues: [], issue_count: 0 };
    case 'warned':
      return { result: 'warned', level: 'offline_drill', finished_at, issues: [PHOTOS_LOGIN], issue_count: 1 };
    case 'failed':
      return {
        result: 'failed',
        level: 'offline_drill',
        finished_at,
        issues: [
          {
            title: 'Ask can answer a question',
            result: 'fail',
            impact: 'Ask can\u2019t answer questions.',
          },
          { ...PHOTOS_LOGIN, result: 'warn' },
          {
            title: 'Photos can be reached from phones',
            result: 'warn',
            impact: 'Phones can\u2019t reach Photos, so backups pause and pictures won\u2019t load.',
          },
        ],
        issue_count: 6,
      };
    case 'failed_no_detail':
      return { result: 'failed', level: 'full', finished_at, issues: [], issue_count: 0 };
    case 'never':
      return { result: null, level: null, finished_at: null, issues: [], issue_count: 0 };
  }
}

export function status(state: MockState, host: string): Status {
  return {
    name: 'Snug Harbor',
    hostname: 'resupply',
    version: '0.1.0',
    time: iso(),
    timezone: 'America/New_York',
    urls: [`http://${host}/`, 'http://harbor.local/', 'http://192.168.1.20/'].filter((u, i, all) => all.indexOf(u) === i),
    connectivity: { state: state.connectivity, since: iso(-3 * HOUR) },
    sharing: { enabled: true, enabled_by: 'user', enabled_at: iso(-3 * HOUR) },
    seaworthy: seaworthy(state.seaworthy),
    stores: { entries: 17, ready: 16, updating: 1, offline: 0, fresh: 14, due: 2, overdue: 1, bytes: 21_840_000_000 },
    last_resupply_at: iso(-2 * DAY),
    next_resupply_at: iso(5 * DAY),
    manifest_version: '2026.11.1',
  };
}

export function sections(state: MockState): Section[] {
  const s = (
    id: Section['id'],
    title: string,
    item_count: number,
    phase: Section['phase'] = 'mvp',
    reason: Section['reason'] = null,
  ): Section => ({ id, title, available: reason === null, reason, path: `/#/${id}`, item_count, phase });
  return [
    s('library', 'Library', BOOKS.length),
    s('maps', 'Maps', 2),
    s('ask', 'Ask', 1, 'mvp', state.askAvailable ? null : 'service_down'),
    s('files', 'Files', FILES.length),
    s('learn', 'Learn', 0, '2', 'coming_later'),
    s('media', 'Media', 1, '2', state.mediaAvailable ? null : 'service_down'),
    s('photos', 'Photos', 1, '3', state.photosReason),
    s('apps', 'Apps', 0, '2', 'coming_later'),
    s('tools', 'Tools', 0, '2', 'coming_later'),
    s('sources', 'Sources', SOURCES.length),
  ];
}

export function mediaInfo(host: string): MediaInfo {
  // Jellyfin's web app has a page per collection type: movies, tv (tvshows), music and books.
  const lib = (
    id: string,
    title: string,
    kind: MediaInfo['libraries'][number]['kind'],
    item_count: number,
    page: string,
    collectionType: string,
  ) => ({
    id,
    title,
    kind,
    item_count,
    url: `/media/web/#/${page}?topParentId=${id}&collectionType=${collectionType}`,
  });
  return {
    libraries: [
      lib('f137a2dd21bbc1b99aa5c0f6bf02a805', 'Movies', 'videos', 42, 'movies', 'movies'),
      lib('a656b907eb3a73532e40e44b968d0225', 'TV', 'videos', 7, 'tv', 'tvshows'),
      lib('7e64e319657a9516ec78490da03edccb', 'Music', 'music', 118, 'music', 'music'),
      lib('4b3d0f1e8a2c4e6f9a1b2c3d4e5f6a7b', 'Audiobooks', 'books', 1, 'books', 'books'),
    ],
    web_url: '/media/web/',
    server_urls: [`http://${host}/media`, 'http://harbor.local/media', 'http://192.168.1.20/media'].filter(
      (u, i, all) => all.indexOf(u) === i,
    ),
  };
}

export function photosInfo(host: string): { server_urls: string[]; port: number } {
  const name = host.replace(/:\d+$/, '');
  return {
    server_urls: [`http://${name}:2283`, 'http://harbor.local:2283', 'http://192.168.1.20:2283'].filter((u, i, all) => all.indexOf(u) === i),
    port: 2283,
  };
}

export function askInfo(state: MockState): AskInfo {
  return {
    available: state.askAvailable,
    reason: state.askAvailable ? null : 'service_down',
    model: { name: 'qwen3:8b', title: 'Qwen3 8B', capabilities: ['completion', 'tools', 'thinking'], context_length: 40960 },
    tools: [
      { name: 'search_library', available: true, description: 'Search the offline library' },
      { name: 'read_article', available: true, description: 'Read a library page' },
      { name: 'search_places', available: true, description: 'Find places on your maps' },
      { name: 'search_my_docs', available: true, description: 'Search documents you added' },
    ],
    uploads: {
      allowed: state.uploadsAllowed,
      reason: state.uploadsAllowed ? null : 'disabled',
      max_bytes: 20_000_000,
      max_files: 5,
      media_types: ['application/pdf', 'text/plain', 'text/markdown'],
    },
    queue: { depth: 0, max: 8 },
    max_tool_rounds: 4,
    retention_days: 30,
  };
}

const OPENSTAX_LICENCE = {
  spdx: 'CC-BY-4.0',
  name: 'Creative Commons Attribution 4.0',
  url: 'https://creativecommons.org/licenses/by/4.0/',
};
const US_GOV = {
  spdx: 'LicenseRef-US-Government-Work',
  name: 'US Government work (public domain in the United States)',
  url: 'https://www.usa.gov/government-copyright',
};

function file(stores: string, item: string, title: string, filename: string, bytes: number, category: FileEntry['category'], licence: FileEntry['licence'], tags: string[]): FileEntry {
  return {
    id: `${item}:${filename}`,
    store_id: stores,
    supply_id: item,
    title,
    filename,
    url: `/files/${stores}/${filename}`,
    bytes,
    media_type: 'application/pdf',
    category,
    tags,
    language: 'en',
    licence,
    updated_at: iso(-20 * DAY),
  };
}

export const FILES: FileEntry[] = [
  file(Stores.openstax, 'openstax-textbooks', 'Anatomy and Physiology 2e', 'anatomy-and-physiology-2e.pdf', 191_000_000, 'education', OPENSTAX_LICENCE, ['biology', 'medicine']),
  file(Stores.openstax, 'openstax-textbooks', 'Microbiology', 'microbiology.pdf', 104_000_000, 'education', OPENSTAX_LICENCE, ['biology']),
  file(Stores.openstax, 'openstax-textbooks', 'Chemistry 2e', 'chemistry-2e.pdf', 88_000_000, 'education', OPENSTAX_LICENCE, ['chemistry']),
  file(Stores.openstax, 'openstax-textbooks', 'College Physics 2e', 'college-physics-2e.pdf', 132_000_000, 'education', OPENSTAX_LICENCE, ['physics']),
  file(Stores.army, 'army-publications', 'Survival (FM 3-05.70)', 'fm-3-05-70-survival.pdf', 9_800_000, 'survival', US_GOV, ['survival', 'shelter', 'water']),
  file(Stores.army, 'army-publications', 'First aid (TC 4-02.1)', 'tc-4-02-1-first-aid.pdf', 6_400_000, 'survival', US_GOV, ['first aid']),
  file(Stores.army, 'army-publications', 'Map reading and land navigation (TC 3-25.26)', 'tc-3-25-26-land-navigation.pdf', 21_000_000, 'survival', US_GOV, ['navigation']),
];

export function fileCollections() {
  const out = new Map<string, { store_id: string; supply_id: string; title: string; category: FileEntry['category']; file_count: number; bytes: number }>();
  for (const f of FILES) {
    const c = out.get(f.store_id) ?? {
      store_id: f.store_id,
      supply_id: f.supply_id,
      title: f.supply_id === 'openstax-textbooks' ? 'OpenStax textbooks' : 'US Army publications',
      category: f.category,
      file_count: 0,
      bytes: 0,
    };
    c.file_count++;
    c.bytes += f.bytes;
    out.set(f.store_id, c);
  }
  return [...out.values()];
}

export interface StoredDocument extends Document {
  text: string;
  data: Uint8Array;
}

function libraryDoc(n: number, title: string, filename: string, text: string): StoredDocument {
  const data = new TextEncoder().encode(text);
  const id = ulid('doc', n);
  return {
    id,
    scope: 'library',
    session_id: null,
    title,
    filename,
    media_type: filename.endsWith('.md') ? 'text/markdown' : 'text/plain',
    bytes: data.length,
    pages: null,
    state: 'ready',
    error: null,
    uploaded_at: iso(-30 * DAY),
    url: `/api/v1/documents/${id}/content`,
    text,
    data,
  };
}

export const LIBRARY_DOCUMENTS: StoredDocument[] = [
  libraryDoc(
    1,
    'Family emergency plan',
    'family-emergency-stow_plan.md',
    '# Family emergency plan\n\nMeeting place: Battery Park, by the north entrance. If the park is unsafe, meet at the Free Public Library on College Street.\n\nOut-of-town contact: Aunt Ruth, 802 555 0142.\n\nWater: 40 litres in the basement, rotated every six months. The generator is in the garage; fuel is in the red cans.\n',
  ),
  libraryDoc(
    2,
    'Generator manual',
    'generator-manual.txt',
    'Portable generator, 3500 W.\n\nNever run the generator indoors or in a garage: carbon monoxide kills. Keep it at least 6 metres from doors and windows.\n\nOil: 0.6 litres of 10W-30. Check before every use. The low-oil sensor stops the engine when the level is low.\n',
  ),
];

function source(
  stores: string,
  item: string,
  title: string,
  category: Source['category'],
  section: Source['section'],
  publisher: string,
  homepage: string,
  licence: Source['licence'],
  attribution: string,
  extra: Partial<Source> = {},
): Source {
  return {
    store_id: stores,
    supply_id: item,
    title,
    summary: null,
    category,
    section,
    publisher,
    homepage,
    variant: 'standard',
    variant_title: null,
    region: null,
    version: '2026-10',
    bytes: 0,
    state: 'ready',
    freshness: 'fresh',
    last_checked_at: iso(-1 * DAY),
    last_resupplied_at: iso(-9 * DAY),
    licence,
    attribution,
    url: null,
    ...extra,
  };
}

export const SOURCES: Source[] = [
  source(Stores.wikiMed, 'wikipedia-en-medicine', 'Wikipedia: medicine (English)', 'medical', 'library', 'Wikimedia Foundation', 'https://en.wikipedia.org/', { ...CC_BY_SA_4, varies: true }, 'Wikipedia contributors, CC BY-SA 4.0. Packaged by Kiwix.', { variant: 'maxi', variant_title: 'Full articles with images', bytes: BOOKS[0]!.bytes, url: BOOKS[0]!.url }),
  source(Stores.mdwiki, 'mdwiki-en', 'WikiProjectMed medical encyclopedia (MDWiki)', 'medical', 'library', 'WikiProjectMed Foundation', 'https://mdwiki.org/', CC_BY_SA_4, 'WikiProjectMed and Wikipedia contributors, CC BY-SA. Packaged by Kiwix.', { variant: 'maxi', bytes: BOOKS[1]!.bytes, url: BOOKS[1]!.url, freshness: 'due' }),
  source(Stores.ifixit, 'ifixit', 'iFixit repair guides', 'repair-diy', 'library', 'iFixit', 'https://www.ifixit.com/', { spdx: 'CC-BY-NC-SA-3.0', name: 'Creative Commons Attribution-NonCommercial-ShareAlike 3.0', url: 'https://creativecommons.org/licenses/by-nc-sa/3.0/' }, 'iFixit and its community, CC BY-NC-SA 3.0. Packaged by Kiwix.', { variant: 'all', bytes: BOOKS[2]!.bytes, url: BOOKS[2]!.url }),
  source(Stores.appropedia, 'appropedia', 'Appropedia', 'survival', 'library', 'Appropedia Foundation', 'https://www.appropedia.org/', CC_BY_SA_4, 'Appropedia contributors, CC BY-SA 4.0. Packaged by Kiwix.', { variant: 'maxi', bytes: BOOKS[3]!.bytes, url: BOOKS[3]!.url, freshness: 'overdue', last_resupplied_at: iso(-140 * DAY) }),
  source(Stores.wikivoyage, 'wikivoyage-en', 'Wikivoyage (English)', 'reference', 'library', 'Wikimedia Foundation', 'https://en.wikivoyage.org/', { ...CC_BY_SA_4, varies: true }, 'Wikivoyage contributors, CC BY-SA 4.0. Packaged by Kiwix.', { variant: 'maxi', bytes: BOOKS[4]!.bytes, url: BOOKS[4]!.url }),
  source(Stores.wikiEs, 'wikipedia-es', 'Wikipedia (Spanish)', 'reference', 'library', 'Wikimedia Foundation', 'https://es.wikipedia.org/', { ...CC_BY_SA_4, varies: true }, 'Colaboradores de Wikipedia, CC BY-SA 4.0. Packaged by Kiwix.', { variant: 'nopic', variant_title: 'Articles without images', bytes: BOOKS[5]!.bytes, url: BOOKS[5]!.url }),
  source(Stores.zimgit, 'zimgit-preparedness', 'Preparedness guides (zimgit)', 'survival', 'library', 'Kiwix', 'https://library.kiwix.org/', { spdx: 'LicenseRef-zimgit', name: 'Varies by document; terms to confirm', url: 'https://github.com/openzim/zimit', varies: true, review: true }, 'Collected by the Kiwix zimgit project from many publishers.', { bytes: BOOKS[6]!.bytes, url: BOOKS[6]!.url, freshness: 'due', state: 'updating' }),
  source(Stores.overview, 'overture-overview', 'World overview map (Overture)', 'maps', 'maps', 'Overture Maps Foundation', 'https://overturemaps.org/', { spdx: 'ODbL-1.0', name: 'Open Database License 1.0', url: 'https://opendatacommons.org/licenses/odbl/1-0/' }, '© OpenStreetMap contributors, Overture Maps Foundation', { variant: 'z6', variant_title: 'Countries and major cities (zoom 0 to 6)', version: RELEASE, bytes: 1_800_000_000, url: '/#/maps' }),
  source(Stores.region, 'overture-region', 'Regional map (Overture)', 'maps', 'maps', 'Overture Maps Foundation', 'https://overturemaps.org/', { spdx: 'ODbL-1.0 AND CDLA-Permissive-2.0 AND LicenseRef-Overture-Addresses', name: 'ODbL 1.0, CDLA Permissive 2.0 and per-source address licences', url: 'https://docs.overturemaps.org/attribution/', varies: true }, '© OpenStreetMap contributors, Overture Maps Foundation, and the sources listed at docs.overturemaps.org/attribution', { region: 'Burlington, Vermont', version: RELEASE, bytes: 412_000_000, url: '/#/maps', last_resupplied_at: iso(-2 * DAY) }),
  source(Stores.search, 'overture-search', 'Offline place and address search (Overture)', 'maps', 'maps', 'Overture Maps Foundation', 'https://docs.overturemaps.org/', { spdx: 'CDLA-Permissive-2.0 AND ODbL-1.0 AND LicenseRef-Overture-Addresses', name: 'CDLA Permissive 2.0, ODbL 1.0 and per-source address licences', url: 'https://docs.overturemaps.org/attribution/', varies: true }, 'Overture Maps Foundation, © OpenStreetMap contributors, and the sources listed at docs.overturemaps.org/attribution', { region: 'Burlington, Vermont', version: RELEASE, bytes: 96_000_000 }),
  source(Stores.qwen, 'ollama-qwen3', 'Qwen3 chat model', 'ai', 'ask', 'Alibaba Qwen team', 'https://ollama.com/library/qwen3', { spdx: 'Apache-2.0', name: 'Apache License 2.0', url: 'https://www.apache.org/licenses/LICENSE-2.0' }, 'Alibaba Qwen team, Apache 2.0', { variant: '8b', variant_title: '8B parameters', version: 'qwen3:8b', bytes: 5_200_000_000, url: '/#/ask' }),
  source(Stores.nomic, 'ollama-nomic-embed-text', 'Nomic text embeddings', 'ai', 'ask', 'Nomic AI', 'https://ollama.com/library/nomic-embed-text', { spdx: 'Apache-2.0', name: 'Apache License 2.0', url: 'https://www.apache.org/licenses/LICENSE-2.0' }, 'Nomic AI, Apache 2.0', { variant: 'latest', bytes: 274_000_000 }),
  source(Stores.openstax, 'openstax-textbooks', 'OpenStax textbooks', 'education', 'files', 'OpenStax, Rice University', 'https://openstax.org/subjects', { spdx: 'CC-BY-4.0 AND CC-BY-NC-SA-4.0', name: 'Creative Commons Attribution 4.0 or Attribution-NonCommercial-ShareAlike 4.0, per book', url: 'https://openstax.org/license', varies: true }, 'OpenStax, Rice University. Each book is credited on its title page.', { variant: 'essential', bytes: 515_000_000, url: '/#/files' }),
  source(Stores.army, 'army-publications', 'US Army publications', 'survival', 'files', 'US Army', 'https://armypubs.army.mil/', US_GOV, 'US Army, public domain.', { bytes: 37_200_000, url: '/#/files' }),
  source(Stores.ollama, 'runtime-ollama', 'Ollama', 'runtime', null, 'Ollama', 'https://ollama.com/', { spdx: 'MIT', name: 'MIT License', url: 'https://opensource.org/license/mit' }, 'Ollama', { variant: 'macos-arm64', version: '0.12.6', bytes: 210_000_000 }),
  source(Stores.kiwix, 'runtime-kiwix-tools', 'kiwix-serve', 'runtime', null, 'Kiwix', 'https://kiwix.org/', { spdx: 'GPL-3.0-or-later', name: 'GNU General Public License v3.0 or later', url: 'https://github.com/kiwix/kiwix-tools/blob/main/COPYING' }, 'Kiwix', { variant: 'macos-arm64', version: '3.8.1', bytes: 32_000_000, source_code: { url: 'https://download.kiwix.org/release/kiwix-tools/kiwix-tools-3.8.1.tar.xz', archive_url: `/files/${Stores.kiwix}/source/runtime-kiwix-tools-3.8.1-source.tar.xz`, archive_bytes: 531_604 } }),
  source(Stores.mapAssets, 'runtime-map-assets', 'Map fonts and icons', 'runtime', null, 'Protomaps', 'https://github.com/protomaps/basemaps-assets', { spdx: 'OFL-1.1 AND MIT', name: 'SIL Open Font License 1.1 (Noto Sans fonts) and MIT (sprites, from tangrams/icons)', url: 'https://github.com/protomaps/basemaps-assets#license' }, 'Noto Sans fonts (SIL OFL 1.1); sprites from Protomaps basemaps-assets, derived from tangrams/icons (MIT).', { bytes: 41_000_000 }),
];

/** A tiny valid one-page PDF with a title line, for `/files/...`. */
export function minimalPdf(title: string): Uint8Array {
  const text = title.replace(/[()\\]/g, '');
  const stream = `BT /F1 24 Tf 72 720 Td (${text}) Tj ET`;
  const objects = [
    '<< /Type /Manifest /Pages 2 0 R >>',
    '<< /Type /Pages /Kids [3 0 R] /Count 1 >>',
    '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>',
    `<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`,
    '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>',
  ];
  let out = '%PDF-1.4\n';
  const offsets: number[] = [];
  objects.forEach((body, i) => {
    offsets.push(out.length);
    out += `${i + 1} 0 obj\n${body}\nendobj\n`;
  });
  const xref = out.length;
  out += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`;
  for (const o of offsets) out += `${String(o).padStart(10, '0')} 00000 n \n`;
  out += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`;
  return new TextEncoder().encode(out);
}
