import { api, isApiError } from '../api/client';
import type { PageProps } from '../app';
import { Icon } from '../components/Icon';
import { QrCode } from '../components/QrCode';
import { ErrorView, Loading, Unavailable } from '../components/States';
import { useAsync, useDocumentTitle } from '../lib/hooks';
import { useStatus } from '../status';
import { qrUrl } from './Home';

/** The address for this browser: the one on the host it reached the portal by, if Immich is served there. */
function webUrl(urls: string[], port: number): string | undefined {
  if (typeof location === 'undefined') return urls[0];
  const here = `${location.protocol}//${location.hostname}:${port}`;
  return urls.find((u) => u === here) ?? urls[0];
}

export function Photos(_: PageProps) {
  useDocumentTitle('Photos');
  const { section } = useStatus();
  const info = section('photos');
  const ready = info?.available === true;
  const { data, error, reload } = useAsync((signal) => (ready ? api.photos(signal) : Promise.resolve(undefined)), [ready]);

  const header = (
    <div class="page-header">
      <h1>Photos</h1>
      <p>Your household’s photos and videos on this Mac, kept by Immich. Phones back up to it over the home network.</p>
    </div>
  );

  const unavailable = isApiError(error, 'section_unavailable') ? error.problem.reason : info && !ready ? info.reason : undefined;
  if (unavailable !== undefined) {
    return (
      <>
        {header}
        <Unavailable reason={unavailable} title="Photos isn't available">
          {unavailable === 'not_stocked' && <p>Add Immich in Settings › Photos in the Snug Harbor app on the Mac.</p>}
          {unavailable === 'waiting_for_login' && (
            <p>This Mac can’t start Photos until someone logs in, for example because FileVault is on. Log in on the Mac, or turn on automatic login, and Photos starts on its own.</p>
          )}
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
  if (!data) {
    return (
      <>
        {header}
        <Loading />
      </>
    );
  }
  const open = webUrl(data.server_urls, data.port);
  const target = qrUrl(data.server_urls);
  return (
    <>
      {header}
      {open && (
        <p>
          <a class="button" href={open}>
            <Icon name="image" size={18} /> Open Immich
          </a>
        </p>
      )}
      <section class="section card" aria-labelledby="photos-apps-title">
        <h2 id="photos-apps-title">Back up your phone with the Immich app</h2>
        <div class="share">
          {target && <QrCode text={target} label={`QR code for ${target}`} />}
          <div>
            <p>
              Install Immich from your app store and enter one of these server addresses, or scan the code. Sign in with the email and
              password the Mac’s admin gave you in Snug Harbor.
            </p>
            <ul>
              {data.server_urls.map((url) => (
                <li key={url}>
                  <span class="mono">{url}</span>
                </li>
              ))}
            </ul>
            <p class="small muted">
              Backups happen when your phone is on the home network. If a name ending in .local doesn't connect, use the number address.
            </p>
          </div>
        </div>
      </section>
    </>
  );
}
