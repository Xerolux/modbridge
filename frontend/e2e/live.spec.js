import { test, expect } from '@playwright/test';

test('idle live views connect before the first periodic heartbeat', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 800 });
  for (const route of ['/', '/control', '/logs']) {
    await page.goto('/#' + route);
    await expect(page.locator('.sidebar-link[href="#' + route + '"]').first()).toHaveAttribute('aria-current', 'page');
    const status = page.locator('main .data-health');
    await expect(status).toContainText(/Live-Updates aktiv|Live updates active/, { timeout: 5000 });
    await expect(status.locator('time')).toBeVisible();
    await expect(status).not.toHaveClass(/stale/);
  }
});
