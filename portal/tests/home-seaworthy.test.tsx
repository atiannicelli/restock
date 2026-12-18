import { cleanup, render, screen } from '@testing-library/preact';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { Section, Status } from '../src/api/types';
import { seaworthy as mockSeaworthy, status as mockStatus } from '../mock/data';
import { defaultState } from '../mock/api';

let current: Status;
let currentSections: Section[] = [];

vi.mock('../src/status', () => ({
  useStatus: () => ({
    status: current,
    sections: currentSections,
    error: undefined,
    unreachable: false,
    reload: () => {},
    section: (id: string) => currentSections.find((s) => s.id === id),
  }),
}));

const { Home } = await import('../src/pages/Home');

function show(seaworthy: Status['seaworthy'], sections: Section[] = []) {
  current = { ...mockStatus(defaultState(), 'harbor.local'), seaworthy };
  currentSections = sections;
  return render(<Home route={{ path: '/', params: new URLSearchParams() }} />);
}

afterEach(cleanup);

describe('Home front page stays clean for household users', () => {
  it('hides seaworthy warnings, failures and attention blocks even when checks failed', () => {
    show({
      result: 'failed',
      level: 'offline_drill',
      finished_at: '2026-11-20T10:00:00Z',
      issues: [
        { result: 'fail', title: "Ask can't answer", impact: "Ask can't answer questions." },
        { result: 'warn', title: 'Photos can start without anyone logged in', impact: 'Stays stopped until login.' },
      ],
      issue_count: 5,
    });
    expect(screen.getByRole('heading', { level: 1 })).toBeTruthy();
    expect(screen.queryByText('Needs attention')).toBeNull();
    expect(screen.queryByText('Needs fixing')).toBeNull();
    expect(screen.queryByText('Worth a look')).toBeNull();
    expect(screen.queryByText(/Not offline-ready/)).toBeNull();
    expect(document.querySelector('.attention')).toBeNull();
    expect(document.querySelector('.ready-line')).toBeNull();
  });

  it('shows only available sections and hides coming-later or unavailable tiles', () => {
    show(mockSeaworthy('warned'), [
      { id: 'library', title: 'Library', available: true, reason: null, path: '/library', item_count: 54, phase: 'mvp' },
      { id: 'learn', title: 'Learn', available: true, reason: null, path: '/learn', item_count: 2, phase: '2' },
      { id: 'media', title: 'Media', available: false, reason: 'service_down', path: '/media', item_count: 0, phase: '2' },
      { id: 'apps', title: 'Apps', available: false, reason: 'coming_later', path: '/apps', item_count: 0, phase: '2' },
    ]);
    expect(screen.getByText('Library')).toBeTruthy();
    expect(screen.getByText('Learn')).toBeTruthy();
    expect(screen.getByText('2 channels')).toBeTruthy();
    expect(screen.queryByText('Media')).toBeNull();
    expect(screen.queryByText('Apps')).toBeNull();
    expect(screen.queryByText('Coming later')).toBeNull();
  });
});
