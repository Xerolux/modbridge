import { expect, test } from '@playwright/test';

// Regression test for the audit log pager. It was broken while builds and
// unit tests stayed green: DataTable ignored totalRecords unless it is lazy,
// and every page click re-created the table, which reset it to page one.
// Only a click in a real browser shows either.

test('audit log pages through the entries', async ({ page }) => {
  // Control requests are audited even when they fail, so an unknown proxy ID
  // seeds one entry per call without touching a real proxy. 25 rows per page
  // keeps the seed small.
  await page.request.get('/api/proxies');
  const csrf = (await page.context().cookies()).find((c) => c.name === 'csrf_token')?.value;
  for (let i = 0; i < 30; i++) {
    const res = await page.request.post('/api/proxies/control', {
      headers: { 'X-CSRF-Token': csrf },
      data: { action: 'start', id: 'audit-seed' },
    });
    expect([401, 403, 429], `seed request ${i} was rejected`).not.toContain(res.status());
  }
  // Audit entries are written asynchronously; the pager only exists once the
  // seeds have all reached the database.
  await expect
    .poll(async () => (await (await page.request.get('/api/audit/logs?limit=100')).json()).length)
    .toBeGreaterThan(30);

  await page.goto('/#/audit', { waitUntil: 'networkidle' });

  const rows = page.locator('.p-datatable tbody tr');
  await expect(rows).not.toHaveCount(0);

  await page.locator('.p-paginator [data-pc-group-section="pagedropdown"]').click();
  await page.locator('.p-select-option', { hasText: /^25$/ }).click();
  await expect(rows).toHaveCount(25);
  const firstRowOnPageOne = await rows.first().innerText();

  const pageTwo = page.waitForRequest(
    (r) => r.method() === 'GET' && /[?&]offset=25(&|$)/.test(r.url())
  );
  await page.locator('.p-paginator-page', { hasText: /^2$/ }).click();
  await pageTwo;

  // The table stays on page two and shows other entries; re-creating it
  // would fall back to page one.
  await expect(page.locator('.p-paginator-page-selected')).toHaveText('2');
  await expect(rows).not.toHaveCount(0);
  await expect(rows.first()).not.toHaveText(firstRowOnPageOne);
});
