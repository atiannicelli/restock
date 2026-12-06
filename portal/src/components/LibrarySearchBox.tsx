import { useEffect, useId, useRef, useState } from 'preact/hooks';
import { api } from '../api/client';
import type { LibrarySuggestion } from '../api/types';
import { useDebounced } from '../lib/hooks';
import { appLink, isLibraryContent, navigate, readerLink } from '../router';
import { Icon } from './Icon';

function suggestionHref(s: LibrarySuggestion): string {
  return isLibraryContent(s.url) ? readerLink(s.url, s.title) : appLink(s.url);
}

/** A search box that suggests article titles as you type, following the ARIA combobox pattern. */
export function LibrarySearchBox({
  initial = '',
  lang,
  books,
  onSearch,
}: {
  initial?: string;
  lang?: string;
  books?: string[];
  onSearch: (q: string) => void;
}) {
  const id = useId();
  const [q, setQ] = useState(initial);
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(-1);
  const [suggestions, setSuggestions] = useState<LibrarySuggestion[]>([]);
  const debounced = useDebounced(q.trim(), 150);
  const blurTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  useEffect(() => setQ(initial), [initial]);

  useEffect(() => {
    if (!debounced || !open) {
      setSuggestions([]);
      return;
    }
    const controller = new AbortController();
    const book = books?.length === 1 ? books[0] : undefined;
    api
      .librarySuggest({ q: debounced, lang: book ? undefined : lang, book, limit: 8 }, controller.signal)
      .then((r) => {
        setSuggestions(r.suggestions);
        setActive(-1);
      })
      .catch(() => setSuggestions([]));
    return () => controller.abort();
  }, [debounced, lang, books?.join(','), open]);

  const listId = `${id}-list`;
  const showList = open && suggestions.length > 0 && q.trim().length > 0;

  const choose = (s: LibrarySuggestion) => {
    setOpen(false);
    if (s.kind === 'full_text') {
      onSearch(s.title);
    } else {
      location.hash = suggestionHref(s);
    }
  };

  return (
    <form
      class="search-row"
      role="search"
      onSubmit={(e) => {
        e.preventDefault();
        setOpen(false);
        if (showList && active >= 0 && suggestions[active]) return choose(suggestions[active]!);
        if (q.trim()) onSearch(q.trim());
      }}
    >
      <div class="combo search-field">
        <label for={`${id}-input`} class="visually-hidden">
          Search the library
        </label>
        <Icon name="search" size={18} />
        <input
          id={`${id}-input`}
          type="search"
          role="combobox"
          list={undefined}
          aria-autocomplete="list"
          aria-expanded={showList}
          aria-controls={listId}
          aria-activedescendant={showList && active >= 0 ? `${id}-opt-${active}` : undefined}
          placeholder="Search articles"
          autocomplete="off"
          enterKeyHint="search"
          value={q}
          onInput={(e) => {
            setQ(e.currentTarget.value);
            setOpen(true);
          }}
          onFocus={() => setOpen(true)}
          onBlur={() => {
            blurTimer.current = setTimeout(() => setOpen(false), 150);
          }}
          onKeyDown={(e) => {
            if (!showList) return;
            if (e.key === 'ArrowDown') {
              e.preventDefault();
              setActive((a) => (a + 1) % suggestions.length);
            } else if (e.key === 'ArrowUp') {
              e.preventDefault();
              setActive((a) => (a <= 0 ? suggestions.length - 1 : a - 1));
            } else if (e.key === 'Escape') {
              setOpen(false);
            }
          }}
        />
        {showList && (
          <ul class="suggestions" id={listId} role="listbox" aria-label="Suggestions">
            {suggestions.map((s, i) => (
              <li
                key={`${s.kind}:${s.url}`}
                id={`${id}-opt-${i}`}
                role="option"
                aria-selected={i === active}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => {
                  clearTimeout(blurTimer.current);
                  choose(s);
                }}
              >
                {s.kind === 'full_text' ? (
                  <>
                    <span>
                      <Icon name="search" size={14} /> Search for “{s.title}”
                    </span>
                    <span class="s-meta">in {s.book_title}</span>
                  </>
                ) : (
                  <>
                    <span>{s.title}</span>
                    <span class="s-meta">{s.book_title}</span>
                  </>
                )}
              </li>
            ))}
          </ul>
        )}
      </div>
      <button class="button" type="submit">
        Search
      </button>
    </form>
  );
}

export function goToLibrarySearch(q: string, lang?: string, books?: string[]): void {
  navigate('/library', { q, lang, books: books?.join(',') });
}
