import { api, isApiError } from '../api/client';
import type { MediaLibrary } from '../api/types';
import type { PageProps } from '../app';
import { Icon, type IconName } from '../components/Icon';
import { QrCode } from '../components/QrCode';
import { Empty, ErrorView, Loading, Unavailable } from '../components/States';
import { pluralize } from '../lib/format';
import { useAsync, useDocumentTitle } from '../lib/hooks';
import { useStatus } from '../status';
import { qrUrl } from './Home';

const KINDS: Record<MediaLibrary['kind'], { icon: IconName; one: string }> = {
  videos: { icon: 'play', one: 'title' },
  music: { icon: 'music', one: 'album' },
  books: { icon: 'library', one: 'book' },
  photos: { icon: 'image', one: 'item' },
  mixed: { icon: 'files', one: 'item' },
};

function Libraries({ libraries }: { libraries: MediaLibrary[] }) {
  if (libraries.length === 0) {
    return <Empty>Jellyfin is still setting up its libraries. Try again in a minute.</Empty>;
  }
  return (
    <ul class="list card">
      {libraries.map((lib) => {
        const kind = KINDS[lib.kind] ?? KINDS.mixed;
        return (
          <li key={lib.id}>
            <a class="list-item" href={lib.url}>
              <Icon name={kind.icon} size={22} />
              <span class="list-body">
                <span class="list-title">{lib.title}</span>
                <span class="list-meta"> · {pluralize(lib.item_count, kind.one)}</span>
              </span>
            </a>
          </li>
        );
      })}
    </ul>
  );
}

function Apps({ urls }: { urls: string[] }) {
  const target = qrUrl(urls);
  return (
    <section class="section card" aria-labelledby="media-apps-title">
      <h2 id="media-apps-title">Watch and listen in the Jellyfin app</h2>
      <div class="share">
        {target && <QrCode text={target} label={`QR code for ${target}`} />}
        <div>
          <p>
            Jellyfin has free apps for phones, tablets, TVs and computers. Install it from your app store, choose{' '}
            <strong>Add Server</strong> and enter one of these addresses, or scan the code:
          </p>
          <ul>
            {urls.map((url) => (
              <li key={url}>
                <span class="mono">{url}</span>
              </li>
            ))}
          </ul>
          <p class="small muted">If a name ending in .local doesn't connect, use the number address.</p>
        </div>
      </div>
    </section>
  );
}

export function Media(_: PageProps) {
  useDocumentTitle('Media');
  const { section, sections } = useStatus();
  const info = section('media');
  // Asks for the libraries only once /sections says Jellyfin can answer, so a stopped server isn't a failed request.
  const ready = info?.available === true;
  const { data, error, reload } = useAsync((signal) => (ready ? api.media(signal) : Promise.resolve(undefined)), [ready]);

  const header = (
    <div class="page-header">
      <h1>Media</h1>
      <p>Films, TV, music and audiobooks on this Mac, played by Jellyfin. They work with or without the internet.</p>
    </div>
  );

  const unavailable = isApiError(error, 'section_unavailable') ? error.problem.reason : info && !ready ? info.reason : undefined;
  if (unavailable !== undefined) {
    return (
      <>
        {header}
        <Unavailable reason={unavailable} title="Media isn't available">
          {unavailable === 'not_stocked' && <p>Add Jellyfin in Settings › Media in the Snug Harbor app on the Mac.</p>}
        </Unavailable>
      </>
    );
  }
  if (error !== undefined) {
    return (
      <>
        {header}
        <ErrorView error={error} retry={reload} />
      </>
    );
  }
  if (!data || !sections) {
    return (
      <>
        {header}
        <Loading />
      </>
    );
  }
  return (
    <>
      {header}
      <p>
        <a class="button" href={data.web_url}>
          <Icon name="play" size={18} /> Open Jellyfin
        </a>
      </p>
      <section class="section" aria-labelledby="media-libraries-title">
        <h2 id="media-libraries-title">Libraries</h2>
        <Libraries libraries={data.libraries} />
      </section>
      {data.server_urls.length > 0 && <Apps urls={data.server_urls} />}
      <section class="section" aria-labelledby="media-accounts-title">
        <h2 id="media-accounts-title">Signing in</h2>
        <p>
          Anyone on this network can sign in as <strong>Household</strong> and leave the password empty. For your own
          account, so Jellyfin remembers where you are in a film or show, ask whoever looks after this Mac.
        </p>
      </section>
    </>
  );
}
