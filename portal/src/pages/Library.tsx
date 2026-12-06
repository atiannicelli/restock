import { Fragment } from 'preact';
import { api, isApiError } from '../api/client';
import type { Book, LibrarySearchResults } from '../api/types';
import type { PageProps } from '../app';
import { Icon } from '../components/Icon';
import { goToLibrarySearch, LibrarySearchBox } from '../components/LibrarySearchBox';
import { LibraryHitItem } from '../components/Results';
import { Empty, ErrorView, Loading, Unavailable } from '../components/States';
import { categoryTitle, formatBytes, formatDate, formatNumber, languageName, pluralize } from '../lib/format';
import { useAsync, useDocumentTitle } from '../lib/hooks';
import { href, navigate, readerLink } from '../router';

const PAGE = 20;

function BookCard({ book }: { book: Book }) {
  const offline = book.state === 'offline';
  return (
    <article class="card book">
      <a class="book-title" href={offline ? undefined : readerLink(book.url, book.title)} aria-disabled={offline}>
        {book.title}
      </a>
      <p>{book.description}</p>
      <div class="book-meta">
        <span class="badge">{categoryTitle(book.category)}</span>
        <span class="badge">{languageName(book.language)}</span>
        <span class="badge">{pluralize(book.article_count, 'article')}</span>
        <span class="badge">{formatBytes(book.bytes)}</span>
        {offline && <span class="badge badge-warn">Drive not connected</span>}
      </div>
      <span class="small muted">
        {book.publisher ? `${book.publisher} · ` : ''}
        {formatDate(book.date)}
      </span>
    </article>
  );
}

function Results({
  q,
  lang,
  books,
  offset,
}: {
  q: string;
  lang: string | undefined;
  books: string[];
  offset: number;
}) {
  const { data, error, loading, reload } = useAsync<LibrarySearchResults>(
    (signal) => api.librarySearch({ q, lang, books: books.length ? books : undefined, limit: PAGE, offset }, signal),
    [q, lang, books.join(','), offset],
  );
  if (error !== undefined) return <ErrorView error={error} retry={reload} />;
  if (!data) return <Loading label="Searching…" />;
  const first = data.offset + 1;
  const last = data.offset + data.results.length;
  return (
    <section aria-labelledby="results-title" aria-busy={loading}>
      <h2 id="results-title" class="small muted">
        {data.total === 0
          ? `No articles in ${languageName(data.lang)} match “${data.q}”.`
          : `${formatNumber(first)}–${formatNumber(last)} of ${pluralize(data.total, 'article')} in ${languageName(data.lang)}`}
      </h2>
      {data.total > 0 && (
        <ul class="list card">
          {data.results.map((hit) => (
            <li key={hit.url}>
              <LibraryHitItem hit={hit} />
            </li>
          ))}
        </ul>
      )}
      {data.other_languages && data.other_languages.length > 0 && (
        <p class="small muted section-note">
          Also search in:{' '}
          {data.other_languages.map((l, i) => (
            <Fragment key={l}>
              {i > 0 && ', '}
              <a href={href('/library', { q, lang: l })}>{languageName(l)}</a>
            </Fragment>
          ))}
        </p>
      )}
      <nav class="pager" aria-label="Result pages">
        {data.offset > 0 && (
          <a class="button button-secondary" href={href('/library', { q, lang, books: books.join(','), offset: Math.max(0, data.offset - PAGE) })}>
            <Icon name="back" size={16} /> Previous
          </a>
        )}
        {data.next_offset !== null && (
          <a class="button button-secondary" href={href('/library', { q, lang, books: books.join(','), offset: data.next_offset })}>
            Next <Icon name="forward" size={16} />
          </a>
        )}
      </nav>
    </section>
  );
}

export function Library({ route }: PageProps) {
  const q = route.params.get('q')?.trim() ?? '';
  const lang = route.params.get('lang') || undefined;
  const books = (route.params.get('books') ?? '').split(',').filter(Boolean);
  const offset = Math.max(0, Number(route.params.get('offset')) || 0);
  useDocumentTitle(q ? `“${q}” in the library` : 'Library');

  const list = useAsync((signal) => api.books({ lang }, signal), [lang]);
  const all = useAsync((signal) => api.books({}, signal), []);
  const languages = all.data?.languages ?? [];

  if (isApiError(list.error, 'section_unavailable')) {
    return (
      <>
        <div class="page-header">
          <h1>Library</h1>
        </div>
        <Unavailable reason={list.error.problem.reason} title="The library isn't available" />
      </>
    );
  }

  const bookNames = books.map((id) => all.data?.books.find((b) => b.id === id)?.title ?? id);

  return (
    <>
      <div class="page-header">
        <h1>Library</h1>
        <p>Encyclopedias, medical references, manuals and guides, stored on this Mac.</p>
      </div>
      <LibrarySearchBox initial={q} lang={lang} books={books} onSearch={(next) => goToLibrarySearch(next, lang, books)} />
      <div class="filters">
        {languages.length > 1 && (
          <label class="small">
            <span class="muted">Language </span>
            <select
              value={lang ?? ''}
              onChange={(e) => navigate('/library', { q, lang: e.currentTarget.value || undefined })}
            >
              <option value="">Your language</option>
              {languages.map((l) => (
                <option key={l.lang} value={l.lang}>
                  {languageName(l.lang)} ({l.count})
                </option>
              ))}
            </select>
          </label>
        )}
        {books.length > 0 && (
          <span class="chip" aria-pressed="true">
            In {bookNames.join(', ')}
            <a href={href('/library', { q, lang })} aria-label="Search all books" class="muted">
              <Icon name="close" size={14} />
            </a>
          </span>
        )}
        <a class="small" href={href('/files')}>
          Textbooks and other files
        </a>
      </div>

      {q ? (
        <Results q={q} lang={lang} books={books} offset={offset} />
      ) : list.error !== undefined ? (
        <ErrorView error={list.error} retry={list.reload} />
      ) : !list.data ? (
        <Loading />
      ) : list.data.books.length === 0 ? (
        <Empty>No books are stocked{lang ? ` in ${languageName(lang)}` : ''} yet.</Empty>
      ) : (
        <section aria-labelledby="books-title">
          <h2 id="books-title">{pluralize(list.data.books.length, 'book')}</h2>
          <div class="grid">
            {list.data.books.map((book) => (
              <BookCard key={book.id} book={book} />
            ))}
          </div>
        </section>
      )}
    </>
  );
}
