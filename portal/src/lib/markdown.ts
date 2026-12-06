import DOMPurify from 'dompurify';
import { Marked } from 'marked';
import type { Citation } from '../api/types';
import { appLink, isLibraryContent, readerLink } from '../router';

const marked = new Marked({ gfm: true, breaks: false, async: false });

const ALLOWED_TAGS = [
  'p', 'br', 'strong', 'em', 'b', 'i', 'del', 'code', 'pre', 'blockquote', 'ul', 'ol', 'li', 'a', 'h1', 'h2', 'h3',
  'h4', 'h5', 'h6', 'table', 'thead', 'tbody', 'tr', 'th', 'td', 'hr', 'sup',
];

/** Where a citation opens in the portal. Library pages go to the reader, map results to the map route. */
export function citationHref(citation: Pick<Citation, 'url' | 'title'>): string {
  if (isLibraryContent(citation.url)) return readerLink(citation.url, citation.title);
  return appLink(citation.url);
}

function rewriteLink(a: HTMLAnchorElement): void {
  const raw = a.getAttribute('href') ?? '';
  if (isLibraryContent(raw)) {
    a.setAttribute('href', readerLink(raw, a.textContent ?? undefined));
  } else if (raw.startsWith('/#/')) {
    a.setAttribute('href', appLink(raw));
  } else if (/^[a-z][a-z0-9+.-]*:/i.test(raw) || raw.startsWith('//')) {
    a.setAttribute('target', '_blank');
    a.setAttribute('rel', 'noopener noreferrer');
    if (/^https?:|^\/\//i.test(raw)) a.classList.add('external');
  }
}

const CITE = /\[(\d{1,3})\]/g;

function linkCitations(root: ParentNode, citations: Map<number, Citation>): void {
  const doc = root.ownerDocument ?? document;
  const walker = doc.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const texts: Text[] = [];
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const parent = (node as Text).parentElement;
    if (parent?.closest('a, code, pre')) continue;
    if (CITE.test((node as Text).data)) texts.push(node as Text);
    CITE.lastIndex = 0;
  }
  for (const text of texts) {
    const fragment = doc.createDocumentFragment();
    let last = 0;
    for (const match of text.data.matchAll(CITE)) {
      const n = Number(match[1]);
      const citation = citations.get(n);
      if (!citation) continue;
      fragment.append(text.data.slice(last, match.index));
      const sup = doc.createElement('sup');
      const a = doc.createElement('a');
      a.className = 'cite';
      a.setAttribute('href', citationHref(citation));
      a.setAttribute('aria-label', `Source ${n}: ${citation.title}`);
      a.textContent = `[${n}]`;
      if (citation.kind === 'document') {
        a.setAttribute('target', '_blank');
        a.setAttribute('rel', 'noopener');
      }
      sup.append(a);
      fragment.append(sup);
      last = match.index + match[0].length;
    }
    if (last === 0) continue;
    fragment.append(text.data.slice(last));
    text.replaceWith(fragment);
  }
}

/**
 * Renders the model's Markdown to sanitised HTML: no images, frames, scripts or inline styles, links that open
 * inside the portal where they can, and `[n]` markers linked to their citations.
 */
export function renderMarkdown(markdown: string, citations: Citation[] = []): string {
  const raw = marked.parse(markdown) as string;
  const fragment = DOMPurify.sanitize(raw, {
    ALLOWED_TAGS,
    ALLOWED_ATTR: ['href', 'title', 'start', 'align'],
    ALLOWED_URI_REGEXP: /^(?:https?:|mailto:|tel:|geo:|#|\/(?!\/))/i,
    RETURN_DOM_FRAGMENT: true,
  });
  if (!fragment) return '';
  for (const a of fragment.querySelectorAll('a')) rewriteLink(a);
  if (citations.length) linkCitations(fragment, new Map(citations.map((c) => [c.n, c])));
  const container = (fragment.ownerDocument ?? document).createElement('div');
  container.append(fragment);
  return container.innerHTML;
}

/** Search snippets may only highlight matches with `<b>`. */
export function sanitizeSnippet(html: string): string {
  return DOMPurify.sanitize(html, { ALLOWED_TAGS: ['b', 'strong', 'em', 'i'], ALLOWED_ATTR: [] });
}
