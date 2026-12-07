import { expect, expectAccessible, resetMock, test } from './fixtures';

test.beforeEach(async ({ page }) => {
  await resetMock(page);
});

test('media lists the libraries and how to connect the Jellyfin apps', async ({ page }) => {
  await page.goto('/');
  await page.getByRole('region', { name: "What's stocked" }).getByRole('link', { name: /^Media/ }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Media' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'Open Jellyfin' })).toHaveAttribute('href', '/media/web/');
  await expect(page.getByRole('link', { name: /^Movies/ })).toHaveAttribute(
    'href',
    '/media/web/#/movies?topParentId=f137a2dd21bbc1b99aa5c0f6bf02a805&collectionType=movies',
  );
  await expect(page.getByText('42 titles')).toBeVisible();
  await expect(page.getByRole('img', { name: 'QR code for http://192.168.1.20/media' })).toBeVisible();
  await expect(page.getByText('http://restock.local/media')).toBeVisible();
  await expectAccessible(page);
});

test('media explains when Jellyfin is not running', async ({ page }) => {
  await resetMock(page, { mediaAvailable: false });
  await page.goto('/#/media');
  await expect(page.getByText("Media isn't available")).toBeVisible();
});
