import type { PageProps } from '../app';
import { Unavailable } from '../components/States';
import { useDocumentTitle } from '../lib/hooks';
import { href } from '../router';
import { useStatus } from '../status';

export function ComingLater({ route }: PageProps) {
  const { section } = useStatus();
  const id = route.path.slice(1) as 'learn' | 'media' | 'apps' | 'tools';
  const info = section(id);
  const title = info?.title ?? id.charAt(0).toUpperCase() + id.slice(1);
  useDocumentTitle(title);
  return (
    <>
      <div class="page-header">
        <h1>{title}</h1>
      </div>
      <Unavailable reason={info?.reason ?? 'coming_later'} title={`${title} isn't here yet`}>
        <a href={href('/')}>Back to home</a>
      </Unavailable>
    </>
  );
}

export function NotFound(_: PageProps) {
  useDocumentTitle('Not found');
  return (
    <>
      <div class="page-header">
        <h1>Page not found</h1>
      </div>
      <p>
        There's nothing at this address. <a href={href('/')}>Go to the home page</a>.
      </p>
    </>
  );
}
