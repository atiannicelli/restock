import { api, isApiError } from '../api/client';
import type { LearnChannel } from '../api/types';
import type { PageProps } from '../app';
import { Icon } from '../components/Icon';
import { Empty, ErrorView, Loading, Unavailable } from '../components/States';
import { useAsync, useDocumentTitle } from '../lib/hooks';
import { useStatus } from '../status';

function Channels({ channels }: { channels: LearnChannel[] }) {
  if (channels.length === 0) {
    return <Empty>Kolibri is still scanning its channels. Try again in a minute.</Empty>;
  }
  return (
    <ul class="list card">
      {channels.map((ch) => (
        <li key={ch.id}>
          <a class="list-item" href={ch.url}>
            <Icon name="spark" size={22} />
            <span class="list-body">
              <span class="list-title">{ch.title}</span>
              {ch.description && <span class="list-meta"> · {ch.description}</span>}
            </span>
          </a>
        </li>
      ))}
    </ul>
  );
}

export function Learn(_: PageProps) {
  useDocumentTitle('Learn');
  const { section, sections } = useStatus();
  const info = section('learn');
  const ready = info?.available === true;
  const { data, error, reload } = useAsync((signal) => (ready ? api.learn(signal) : Promise.resolve(undefined)), [ready]);

  const header = (
    <div class="page-header">
      <h1>Learn</h1>
      <p>Interactive courses, videos and exercises on this Mac, served by Kolibri. They work with or without the internet.</p>
    </div>
  );

  const unavailable = isApiError(error, 'section_unavailable') ? error.problem.reason : info && !ready ? info.reason : undefined;
  if (unavailable !== undefined) {
    return (
      <>
        {header}
        <Unavailable reason={unavailable} title="Learn isn't available">
          {unavailable === 'not_stowed' && <p>Add a Kolibri channel in the Snug Harbor app on the Mac.</p>}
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
        <a class="button" href="/learn/">
          <Icon name="spark" size={18} /> Open Kolibri
        </a>
      </p>
      <section class="section" aria-labelledby="learn-channels-title">
        <h2 id="learn-channels-title">Channels</h2>
        <Channels channels={data.channels} />
      </section>
      <section class="section" aria-labelledby="learn-accounts-title">
        <h2 id="learn-accounts-title">Signing in</h2>
        <p>
          Anyone on this network can browse courses as a guest. To save your progress across lessons and exercises, sign
          in with the username and password the Mac’s admin gave you in Snug Harbor.
        </p>
      </section>
    </>
  );
}
