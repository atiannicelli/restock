import { expect, expectAccessible, resetMock, test } from './fixtures';

test.beforeEach(async ({ page }) => {
  await resetMock(page);
});

test('home shows what is stowed cleanly', async ({ page }) => {
  await page.goto('/');
  await expect(page.getByRole('heading', { level: 1, name: 'The internet is down' })).toBeVisible();
  const stowed = page.getByRole('region', { name: "What's stowed" });
  for (const name of ['Library', 'Maps', 'Ask', 'Files', 'Sources']) {
    await expect(stowed.getByRole('link', { name: new RegExp(`^${name}`) })).toBeVisible();
  }
  await expect(page.getByText('Coming later')).toHaveCount(0);
  await expectAccessible(page);
});

test('home stays clean and warning-free even when an offline check fails', async ({ page }) => {
  await resetMock(page, { seaworthy: 'failed' });
  await page.goto('/');
  await expect(page.getByText(/Not offline-ready yet/)).toHaveCount(0);
  await expect(page.locator('.attention')).toHaveCount(0);
  await expect(page.getByText('Needs attention')).toHaveCount(0);
  await expectAccessible(page);
});

test('home shows no problem list when the offline check passed', async ({ page }) => {
  await page.goto('/');
  await expect(page.getByText('Needs attention')).toHaveCount(0);
});

test('home says so when the internet is back', async ({ page }) => {
  await resetMock(page, { connectivity: 'online' });
  await page.goto('/');
  await expect(page.getByRole('heading', { level: 1, name: 'The internet is up' })).toBeVisible();
});

test('search everything finds library pages and places', async ({ page }) => {
  await page.goto('/#/search?q=water');
  await expect(page.getByRole('heading', { level: 1, name: 'Results for “water”' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'Solar water disinfection' }).first()).toBeVisible();
  await expectAccessible(page);
});

test('sources lists the licence of every stowed item', async ({ page }) => {
  await page.goto('/#/sources');
  await expect(page.getByRole('heading', { level: 1, name: 'Sources' })).toBeVisible();
  await expect(page.getByText('Overture Maps Foundation').first()).toBeVisible();
  await expect(page.getByText(/CC BY-SA/).first()).toBeVisible();
  await expect(page.getByText(/ODbL/).first()).toBeVisible();
  await expectAccessible(page);
});

test('sources links the notices of the software Snug Harbor is built on', async ({ page, request }) => {
  await page.goto('/#/sources');
  const link = page.getByRole('link', { name: 'third-party notices' });
  await expect(link).toHaveAttribute('href', '/third-party-notices.txt');
  const res = await request.get('/third-party-notices.txt');
  expect(res.ok()).toBe(true);
  expect(res.headers()['content-type']).toContain('text/plain');
  const text = await res.text();
  for (const name of ['maplibre-gl', 'preact', 'Sparkle', 'github.com/mattn/go-sqlite3']) expect(text).toContain(name);
});

test('sources offers the source code of copyleft software', async ({ page, request }) => {
  await page.goto('/#/sources');
  const card = page.getByRole('article', { name: 'kiwix-serve' });
  await expect(card.getByText('GNU General Public License v3.0 or later')).toBeVisible();
  const local = card.getByRole('link', { name: /^Download \(/ });
  const href = await local.getAttribute('href');
  expect(href).toMatch(/^\/files\/stk_[0-9A-Z]+\/source\/runtime-kiwix-tools-3\.8\.1-source\.tar\.xz$/);
  expect((await request.get(href!)).ok()).toBe(true);
  await expect(card.getByRole('link', { name: /from the publisher/ })).toHaveAttribute(
    'href',
    'https://download.kiwix.org/release/kiwix-tools/kiwix-tools-3.8.1.tar.xz',
  );
});

test('files lists downloads', async ({ page }) => {
  await page.goto('/#/files');
  await expect(page.getByRole('heading', { level: 1, name: 'Files' })).toBeVisible();
  await expectAccessible(page);
});
