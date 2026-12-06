import type { Page } from '@playwright/test';
import { expect, expectAccessible, resetMock, test } from './fixtures';

test.beforeEach(async ({ page }) => {
  await resetMock(page);
});

async function mapIsDrawn(page: Page) {
  const canvas = page.locator('canvas.maplibregl-canvas');
  await expect(canvas).toBeVisible();
  const box = await canvas.boundingBox();
  const viewport = page.viewportSize()!;
  expect(box!.width).toBeGreaterThan(viewport.width * 0.9);
  await page.waitForFunction(() => document.querySelector('.maps')?.getAttribute('data-ready') === 'true');
}

test('draws the stocked map from local tiles', async ({ page }) => {
  const tiles: string[] = [];
  page.on('request', (req) => {
    if (req.url().includes('/maps/data/')) tiles.push(req.url());
  });
  await page.goto('/#/maps');
  await mapIsDrawn(page);
  expect(tiles.length).toBeGreaterThan(0);
  expect(tiles.every((url) => url.includes('.pmtiles'))).toBe(true);
  await expectAccessible(page, ['canvas.maplibregl-canvas']);
});

test('always shows the OpenStreetMap and Overture credits on the map', async ({ page }) => {
  await page.goto('/#/maps');
  await mapIsDrawn(page);
  const credit = page.locator('.map-attribution summary');
  await expect(credit).toBeVisible();
  await expect(credit).toContainText('© OpenStreetMap contributors · © Overture Maps Foundation');
  await credit.click();
  await expect(page.locator('.map-attribution li')).toHaveText(['© OpenStreetMap contributors', 'Overture Maps Foundation']);
  await expect(page.getByRole('link', { name: 'All sources and licences' })).toHaveAttribute('href', '#/sources');
});

test('finds a place by name and shows its details', async ({ page }) => {
  await page.goto('/#/maps');
  await mapIsDrawn(page);
  const box = page.getByRole('searchbox', { name: 'Search places, addresses and areas' });
  await box.fill('hospital');
  await box.press('Enter');
  await expect(page).toHaveURL(/#\/maps\?q=hospital/);
  const result = page.getByRole('button', { name: /^Lakeview Medical Center/ });
  await expect(result).toBeVisible();
  await result.click();
  await expect(page.getByRole('heading', { level: 2, name: 'Lakeview Medical Center' })).toBeVisible();
  await expect(page.getByText('111 Colchester Avenue').first()).toBeVisible();
});

test('finds the nearest help from a chip', async ({ page }) => {
  await page.goto('/#/maps');
  await mapIsDrawn(page);
  await page.getByRole('group', { name: 'Find the nearest' }).getByRole('button', { name: 'Pharmacies' }).click();
  await expect(page).toHaveURL(/group=pharmacy/);
  await expect(page.getByRole('heading', { level: 2, name: /Nearest pharmacies/i })).toBeVisible();
  await expect(page.locator('.map-panel-body li').first()).toContainText(/\d/);
});

test('switches to the dark style', async ({ page }) => {
  await page.goto('/#/maps');
  await mapIsDrawn(page);
  await page.getByRole('button', { name: 'Map style' }).click();
  const dark = page.waitForResponse((res) => res.url().endsWith('/styles/dark.json') && res.ok());
  await page.getByRole('radio', { name: /Dark/ }).click();
  await dark;
  await page.reload();
  await mapIsDrawn(page);
  await page.getByRole('button', { name: 'Map style' }).click();
  await expect(page.getByRole('radio', { name: /Dark/ })).toBeChecked();
});
