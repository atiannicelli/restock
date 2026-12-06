import { describe, expect, it } from 'vitest';
import { compassWord, formatBytes, formatDistance, pluralize } from '../src/lib/format';

describe('format', () => {
  it('formats sizes and distances for the reader’s locale', () => {
    expect(formatBytes(512, 'en-GB')).toBe('512 bytes');
    expect(formatBytes(1_500_000_000, 'en-GB')).toMatch(/^1\.5 GB$/);
    expect(formatDistance(850, 'en-IE')).toBe('850 m');
    expect(formatDistance(12_400, 'en-IE')).toMatch(/^12 km$/);
    expect(formatDistance(1609.344 * 3, 'en-US')).toMatch(/^3(\.0)? mi$/);
    expect(formatDistance(1609.344 * 3, 'en-GB')).toMatch(/^3(\.0)? mi$/);
  });

  it('pluralises and names compass points', () => {
    expect(pluralize(1, 'book')).toBe('1 book');
    expect(pluralize(3, 'library', 'libraries')).toBe('3 libraries');
    expect(compassWord(0)).toBe('north');
    expect(compassWord(225)).toBe('southwest');
  });
});
