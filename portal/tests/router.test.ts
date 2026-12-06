import { describe, expect, it } from 'vitest';
import { appLink, href, parseHash } from '../src/router';
import { safeLibraryUrl } from '../src/pages/Reader';

describe('router', () => {
  it('parses hash routes', () => {
    const route = parseHash('#/maps?place=abc&zoom=14');
    expect(route.path).toBe('/maps');
    expect(route.params.get('place')).toBe('abc');
    expect(parseHash('').path).toBe('/');
    expect(parseHash('#library').path).toBe('/library');
  });

  it('builds links without empty values', () => {
    expect(href('/maps', { q: 'water', lat: 0, place: '', near: null, group: false })).toBe('#/maps?q=water&lat=0');
    expect(appLink('/#/maps?place=a')).toBe('#/maps?place=a');
    expect(appLink('/files/x.pdf')).toBe('/files/x.pdf');
  });
});

describe('safeLibraryUrl', () => {
  it('only opens stocked library pages from this origin', () => {
    expect(safeLibraryUrl('/library/content/wikem/A/Burns?x=1#top')).toBe('/library/content/wikem/A/Burns?x=1#top');
    expect(safeLibraryUrl(`${location.origin}/library/content/a/b`)).toBe('/library/content/a/b');
    expect(safeLibraryUrl('https://evil.example/library/content/a')).toBeNull();
    expect(safeLibraryUrl('//evil.example/library/content/a')).toBeNull();
    expect(safeLibraryUrl('/api/v1/status')).toBeNull();
    expect(safeLibraryUrl('javascript:alert(1)')).toBeNull();
    expect(safeLibraryUrl(null)).toBeNull();
  });
});
