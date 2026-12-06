import { describe, expect, it } from 'vitest';
import type { Citation } from '../src/api/types';
import { citationHref, renderMarkdown, sanitizeSnippet } from '../src/lib/markdown';

const citations = [
  { n: 1, kind: 'library', title: 'Hypothermia', url: '/library/content/wikem_en/A/Hypothermia' },
  { n: 2, kind: 'place', title: 'Hospital', url: '/#/maps?place=abc' },
] as Citation[];

function dom(html: string): HTMLElement {
  const div = document.createElement('div');
  div.innerHTML = html;
  return div;
}

describe('renderMarkdown', () => {
  it('strips scripts, images, handlers and javascript links', () => {
    const html = renderMarkdown('Hi <script>alert(1)</script><img src=x onerror=alert(1)> [x](javascript:alert(1)) <b onclick="x()">b</b>');
    expect(html).not.toMatch(/script|<img|onerror|onclick|javascript:/i);
  });

  it('links citation markers outside code', () => {
    const root = dom(renderMarkdown('Warm slowly [1] and go to hospital [2]. `[1]` [9]', citations));
    const cites = [...root.querySelectorAll('a.cite')];
    expect(cites.map((a) => a.getAttribute('href'))).toEqual([
      '#/library/read?url=%2Flibrary%2Fcontent%2Fwikem_en%2FA%2FHypothermia&title=Hypothermia',
      '#/maps?place=abc',
    ]);
    expect(root.querySelector('code')!.textContent).toBe('[1]');
    expect(root.textContent).toContain('[9]');
  });

  it('opens library links in the reader and marks external links', () => {
    const root = dom(renderMarkdown('[Burns](/library/content/wikem_en/A/Burns) and [site](https://example.org/a)'));
    const [library, external] = [...root.querySelectorAll('a')];
    expect(library!.getAttribute('href')).toBe('#/library/read?url=%2Flibrary%2Fcontent%2Fwikem_en%2FA%2FBurns&title=Burns');
    expect(external!.getAttribute('target')).toBe('_blank');
    expect(external!.getAttribute('rel')).toBe('noopener noreferrer');
    expect(external!.classList.contains('external')).toBe(true);
  });
});

describe('citationHref', () => {
  it('turns portal routes into hash links', () => {
    expect(citationHref(citations[1]!)).toBe('#/maps?place=abc');
  });
});

describe('sanitizeSnippet', () => {
  it('keeps only emphasis', () => {
    expect(sanitizeSnippet('<b>boil</b> <a href="/x">water</a><img src=x>')).toBe('<b>boil</b> water');
  });
});
