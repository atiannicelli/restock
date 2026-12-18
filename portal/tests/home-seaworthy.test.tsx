import { cleanup, render, screen, within } from '@testing-library/preact';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { Status } from '../src/api/types';
import { seaworthy as mockSeaworthy, status as mockStatus } from '../mock/data';
import { defaultState } from '../mock/api';

let current: Status;

vi.mock('../src/status', () => ({
  useStatus: () => ({ status: current, sections: [], error: undefined, unreachable: false, reload: () => {}, section: () => undefined }),
}));

const { Home } = await import('../src/pages/Home');

function show(seaworthy: Status['seaworthy']) {
  current = { ...mockStatus(defaultState(), 'harbor.local'), seaworthy };
  return render(<Home route={{ path: '/', params: new URLSearchParams() }} />);
}

const issue = (result: 'warn' | 'fail', title: string, impact: string) => ({ result, title, impact });

afterEach(cleanup);

describe('Home seaworthy guidance', () => {
  it('shows no block when the check passed', () => {
    show(mockSeaworthy('passed'));
    expect(screen.getByText(/Offline-ready/)).toBeTruthy();
    expect(screen.queryByText('Needs attention')).toBeNull();
    expect(document.querySelector('.attention')).toBeNull();
  });

  it('shows no block when the check never ran', () => {
    show(mockSeaworthy('never'));
    expect(screen.getByText(/hasn't run yet/)).toBeTruthy();
    expect(document.querySelector('.attention')).toBeNull();
  });

  it('lists failures before warnings with words, impact and the "and N more" line', () => {
    show({
      result: 'failed',
      level: 'offline_drill',
      finished_at: '2026-11-20T10:00:00Z',
      issues: [issue('fail', "Ask can't answer", "Ask can't answer questions."), issue('warn', 'Photos can start without anyone logged in', 'Stays stopped until login.')],
      issue_count: 5,
    });
    expect(screen.getByText(/open the Snug Harbor app on the Mac/)).toBeTruthy();
    const list = document.querySelector('.attention-list') as HTMLElement;
    const items = within(list).getAllByRole('listitem');
    expect(items).toHaveLength(2);
    expect(items[0]!.textContent).toContain('Needs fixing');
    expect(items[0]!.textContent).toContain("Ask can't answer questions.");
    expect(items[1]!.textContent).toContain('Worth a look');
    expect(items[1]!.textContent).toContain('Stays stopped until login.');
    expect(screen.getByText('and 3 more checks')).toBeTruthy();
  });

  it('says "1 more check" in the singular and omits the line when nothing is hidden', () => {
    const base = { level: 'offline_drill', finished_at: '2026-11-20T10:00:00Z' } as const;
    const { unmount } = show({ ...base, result: 'warned', issues: [issue('warn', 'A', 'a impact')], issue_count: 2 });
    expect(screen.getByText('and 1 more check')).toBeTruthy();
    unmount();
    show({ ...base, result: 'warned', issues: [issue('warn', 'A', 'a impact')], issue_count: 1 });
    expect(screen.queryByText(/more check/)).toBeNull();
  });

  it('does not render an empty impact paragraph', () => {
    show({
      result: 'warned',
      level: 'offline_drill',
      finished_at: '2026-11-20T10:00:00Z',
      issues: [issue('warn', 'Old run', '')],
      issue_count: 1,
    });
    expect(screen.getByText('Old run')).toBeTruthy();
    expect(document.querySelector('.attention-impact')).toBeNull();
  });

  it('keeps the hero sentence without a block when a failed run has no issues', () => {
    show(mockSeaworthy('failed_no_detail'));
    expect(screen.getByText(/Not offline-ready yet/)).toBeTruthy();
    expect(screen.getByText(/open the Snug Harbor app on the Mac/)).toBeTruthy();
    expect(document.querySelector('.attention')).toBeNull();
  });
});
