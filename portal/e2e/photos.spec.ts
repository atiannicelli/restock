import { expect, expectAccessible, resetMock, test } from './fixtures';

test.beforeEach(async ({ page }) => {
  await resetMock(page);
});

test('photos shows how to connect the Immich apps', async ({ page }) => {
  await page.goto('/');
  await page.getByRole('region', { name: "What's stocked" }).getByRole('link', { name: /^Photos/ }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Photos' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'Open Immich' })).toHaveAttribute('href', /:2283$/);
  await expect(page.getByRole('img', { name: 'QR code for http://192.168.1.20:2283' })).toBeVisible();
  await expect(page.getByText('http://restock.local:2283')).toBeVisible();
  await expectAccessible(page);
});

test('photos says it starts when the admin logs in', async ({ page }) => {
  await resetMock(page, { photosReason: 'waiting_for_login' });
  await page.goto('/#/photos');
  await expect(page.getByText("Photos isn't available")).toBeVisible();
  await expect(page.getByText('Photos starts when the admin logs in to the Mac.')).toBeVisible();
});
