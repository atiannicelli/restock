import { api, isApiError } from '../api/client';
import type { FileEntry } from '../api/types';
import type { PageProps } from '../app';
import { Icon } from '../components/Icon';
import { Empty, ErrorView, Loading, Unavailable } from '../components/States';
import { categoryTitle, formatBytes, formatNumber, languageName, pluralize } from '../lib/format';
import { useAsync, useDocumentTitle } from '../lib/hooks';
import { href, navigate } from '../router';

const PAGE = 50;

function extension(file: FileEntry): string {
  const ext = /\.([a-z0-9]{1,5})$/i.exec(file.filename)?.[1];
  return (ext ?? file.media_type.split('/')[1] ?? 'file').toUpperCase().slice(0, 4);
}

function FileItem({ file }: { file: FileEntry }) {
  return (
    <a class="list-item" href={file.url} target="_blank" rel="noopener">
      <span class="file-icon" aria-hidden="true">
        {extension(file)}
      </span>
      <span class="list-body">
        <span class="list-title">{file.title}</span>
        <span class="list-meta list-sub">
          {[
            formatBytes(file.bytes),
            categoryTitle(file.category),
            file.language ? languageName(file.language) : null,
            file.licence?.name ?? null,
          ]
            .filter(Boolean)
            .join(' · ')}
        </span>
      </span>
    </a>
  );
}

export function Files({ route }: PageProps) {
  const q = route.params.get('q')?.trim() ?? '';
  const stores = route.params.get('stores') || undefined;
  const offset = Math.max(0, Number(route.params.get('offset')) || 0);
  useDocumentTitle('Files');
  const { data, error, loading, reload } = useAsync(
    (signal) => api.files({ q: q || undefined, store_id: stores, limit: PAGE, offset }, signal),
    [q, stores, offset],
  );

  if (isApiError(error, 'section_unavailable')) {
    return (
      <>
        <div class="page-header">
          <h1>Files</h1>
        </div>
        <Unavailable reason={error.problem.reason} title="No files are available" />
      </>
    );
  }

  return (
    <>
      <div class="page-header">
        <h1>Files</h1>
        <p>Textbooks, manuals and other downloads stowed on this Mac. They open in your browser.</p>
      </div>
      <form
        class="search-row"
        role="search"
        onSubmit={(e) => {
          e.preventDefault();
          const value = new FormData(e.currentTarget).get('q');
          navigate('/files', { q: typeof value === 'string' ? value.trim() : '', stores });
        }}
      >
        <label class="search-field">
          <span class="visually-hidden">Search files</span>
          <Icon name="search" size={18} />
          <input key={q} type="search" name="q" placeholder="Search files" defaultValue={q} enterKeyHint="search" />
        </label>
        <button class="button" type="submit">
          Search
        </button>
      </form>
      {data && data.collections.length > 1 && (
        <div class="chips filters" role="group" aria-label="Collections">
          <a class="chip" href={href('/files', { q })} aria-current={stores ? undefined : 'true'}>
            All
          </a>
          {data.collections.map((c) => (
            <a key={c.store_id} class="chip" href={href('/files', { q, stores: c.store_id })} aria-current={stores === c.store_id ? 'true' : undefined}>
              {c.title} <span class="muted">({formatNumber(c.file_count)})</span>
            </a>
          ))}
        </div>
      )}
      {error !== undefined ? (
        <ErrorView error={error} retry={reload} />
      ) : !data ? (
        <Loading />
      ) : data.files.length === 0 ? (
        <Empty>{q ? `No files match “${q}”.` : 'No files are stowed yet.'}</Empty>
      ) : (
        <section aria-labelledby="files-title" aria-busy={loading}>
          <h2 id="files-title" class="small muted">
            {pluralize(data.total, 'file')}
            {q ? ` matching “${q}”` : ''}
          </h2>
          <ul class="list card">
            {data.files.map((file) => (
              <li key={file.id}>
                <FileItem file={file} />
              </li>
            ))}
          </ul>
          <nav class="pager" aria-label="Result pages">
            {data.offset > 0 && (
              <a class="button button-secondary" href={href('/files', { q, stores, offset: Math.max(0, data.offset - PAGE) })}>
                Previous
              </a>
            )}
            {data.next_offset !== null && (
              <a class="button button-secondary" href={href('/files', { q, stores, offset: data.next_offset })}>
                Next
              </a>
            )}
          </nav>
        </section>
      )}
    </>
  );
}
