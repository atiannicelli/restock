import { expect, expectAccessible, resetMock, test } from './fixtures';

test.beforeEach(async ({ page }) => {
  await resetMock(page);
});

test('searches the library and opens an article in the reader', async ({ page }) => {
  await page.goto('/#/library');
  await expect(page.getByRole('heading', { level: 1, name: 'Library' })).toBeVisible();
  await expectAccessible(page);

  const box = page.getByRole('combobox', { name: 'Search the library' });
  await box.fill('water');
  await box.press('Enter');
  await expect(page).toHaveURL(/#\/library\?q=water/);
  const result = page.getByRole('link', { name: 'Solar water disinfection' });
  await expect(result).toBeVisible();
  await expect(page.locator('.list b').first()).toHaveText(/water/i);

  await result.click();
  await expect(page).toHaveURL(/#\/library\/read\?/);
  await expect(page.getByRole('heading', { level: 1, name: 'Solar water disinfection' })).toBeVisible();
  const article = page.frameLocator('iframe');
  await expect(article.getByRole('heading', { level: 1 })).toHaveText(/Solar water disinfection/);

  await page.getByRole('button', { name: 'Back' }).click();
  await expect(page).toHaveURL(/#\/library\?q=water/);
});

test('suggests titles as you type', async ({ page }) => {
  await page.goto('/#/library');
  const box = page.getByRole('combobox', { name: 'Search the library' });
  await box.pressSequentially('hypo');
  const option = page.getByRole('option', { name: /Hypothermia/ }).first();
  await expect(option).toBeVisible();
  await option.click();
  await expect(page).toHaveURL(/#\/library\/read\?/);
});
