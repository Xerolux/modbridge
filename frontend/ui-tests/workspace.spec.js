import { test, expect } from '@playwright/test';
const proxies = [{ id: 'test-proxy', name: 'Energy meter · Main building', status: 'Running', listen_addr: ':5020', target_addr: '127.0.0.1:502', requests: 1234, active_connections: 2, tags: [] }];
async function mockApi(page) {
  await page.route('**/api/**', route => {
    const path = new URL(route.request().url()).pathname;
    let data = {};
    if (path === '/api/me') data = { username: 'admin', role: 'admin', permissions: [] };
    if (path === '/api/proxies') data = proxies;
    if (['/api/devices','/api/logs','/api/users','/api/audit/logs'].includes(path)) data = [];
    if (path.endsWith('/stream')) return route.fulfill({ contentType: 'text/event-stream', body: ': connected\n\n' });
    return route.fulfill({ json: data });
  });
}
for (const width of [360, 768, 1440]) {
  test(`pages render and navigation fits at ${width}px`, async ({ page }) => {
    const errors = [];
    page.on('pageerror', error => errors.push(error.stack));
    await page.setViewportSize({ width, height: 900 });
    await mockApi(page);
    for (const path of ['/', '/config', '/control', '/devices', '/logs', '/users', '/audit', '/system', '/setup', '/updates', '/']) {
      const started = Date.now();
      await page.goto(`/#${path}`);
      await expect(page.locator(`.sidebar-link[href="#${path}"]`).first()).toHaveAttribute('aria-current', 'page');
      await expect(page.locator('main')).toBeVisible();
      await expect(page.locator('main h1').first()).toBeVisible();
      expect(Date.now() - started, `route ${path} should render within 5 seconds`).toBeLessThan(5000);
      if (path === '/') {
        await expect(page.locator('.widget-shell')).toHaveCount(1);
        expect(await page.locator('.dashboard-actions button').evaluateAll(buttons =>
          buttons.every(button => button.scrollWidth <= button.clientWidth + 1))).toBe(true);
        await page.screenshot({ path: `test-results/dashboard-${width}.png`, fullPage: true });
      }
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    }
    if (width < 1024) {
      await page.getByRole('button', { name: 'Navigation öffnen' }).click();
      await expect(page.getByRole('dialog', { name: 'Hauptnavigation' })).toBeVisible();
      await page.keyboard.press('Escape');
      await expect(page.getByRole('dialog', { name: 'Hauptnavigation' })).toHaveCount(0);
      await page.getByRole('button', { name: 'Navigation öffnen' }).click();
      await expect(page.getByRole('dialog', { name: 'Hauptnavigation' })).toBeVisible();
      await expect(page.locator('body')).toHaveCSS('overflow', 'hidden');
      await page.setViewportSize({ width: 1280, height: 900 });
      await expect(page.getByRole('dialog', { name: 'Hauptnavigation' })).toHaveCount(0);
      await expect(page.locator('body')).not.toHaveCSS('overflow', 'hidden');
      await expect(page.locator('main')).toBeFocused();
      await page.setViewportSize({ width, height: 900 });
      await expect(page.getByRole('dialog', { name: 'Hauptnavigation' })).toHaveCount(0);
    }
    expect(errors).toEqual([]);
  });
}
test('dashboard recovers widgets after initial API failure', async ({ page }) => {
  await mockApi(page);
  let failed = true;
  await page.route('**/api/proxies', route => route.fulfill(failed ? { status: 500, body: 'Unavailable' } : { json: proxies }));
  await page.goto('/#/');
  await expect(page.getByText('Dashboard konnte nicht geladen werden')).toBeVisible();
  failed = false;
  await page.getByRole('button', { name: 'Erneut versuchen' }).click();
  await expect(page.locator('.widget-shell')).toHaveCount(1);
  await expect(page.locator('.widget-shell')).toContainText(proxies[0].name);
});
test('failed lazy page shows recovery without automatic reload loop', async ({ page }) => {
  await mockApi(page);
  await page.goto('/#/');
  await expect(page.locator('.widget-shell')).toHaveCount(1);
  await page.route('**/Config-*.js', route => route.abort());
  await page.locator('.sidebar-link[href="#/config"]').click();
  await expect(page.getByRole('alert')).toContainText('Die Seite konnte nicht geladen werden');
  await expect(page.getByRole('button', { name: 'Seite neu laden' })).toBeVisible();
  await page.unroute('**/Config-*.js');
  await page.getByRole('button', { name: 'Seite neu laden' }).click();
  await expect(page.locator('.config-shell')).toBeVisible();
});

for (const theme of ['light', 'dark', 'bw']) {
  test(`dashboard and settings remain readable in ${theme} theme`, async ({ page }) => {
    await mockApi(page);
    await page.addInitScript(theme => localStorage.setItem('modbridge_theme', theme), theme);
    await page.goto('/#/');
    await expect(page.locator('.widget-shell')).toBeVisible();
    await expect(page.locator('html')).toHaveClass(new RegExp(theme));
    await page.screenshot({ path: `test-results/theme-${theme}.png`, fullPage: true });
    await page.locator('.sidebar-link[href="#/config"]').click();
    await expect(page.locator('.config-shell')).toBeVisible();
    await page.screenshot({ path: `test-results/settings-${theme}.png`, fullPage: true });
  });
}

test('dashboard shares the initial proxy request and preserves the last successful result on refresh failure', async ({ page }) => {
  await mockApi(page);
  await page.route('**/api/proxies/stream', route => route.abort());
  let requests = 0;
  let failed = false;
  await page.route('**/api/proxies', async route => {
    requests++;
    await new Promise(resolve => setTimeout(resolve, 150));
    return route.fulfill(failed ? { status: 500 } : { json: proxies });
  });
  await page.goto('/#/');
  await expect(page.locator('.widget-shell')).toHaveCount(1);
  const status = page.locator('main .data-health');
  const lastSuccess = status.locator('time');
  await expect(lastSuccess).toBeVisible();
  expect(requests).toBe(1);
  const timestamp = await lastSuccess.getAttribute('datetime');

  failed = true;
  await status.getByRole('button').click();
  await expect(status.getByRole('button')).toBeDisabled();
  await expect(status).toContainText('Aktualisierung fehlgeschlagen');
  await expect(status.getByRole('button')).toBeEnabled();
  await expect(lastSuccess).toHaveAttribute('datetime', timestamp);
  await expect(page.locator('.widget-shell')).toContainText(proxies[0].name);
});

test('security settings remove only the wildcard and show when a restart is required', async ({ page }) => {
  await mockApi(page);
  let saved;
  await page.route('**/api/config/system', route => {
    if (route.request().method() === 'PUT') {
      saved = route.request().postDataJSON();
      return route.fulfill({ json: {} });
    }
    return route.fulfill({ json: { cors_allowed_origins: ['*', 'https://panel.example.net:8443'] } });
  });
  await page.setViewportSize({ width: 360, height: 900 });
  await page.goto('/#/config');
  await page.getByRole('tab', { name: 'Sicherheit' }).click();
  await expect(page.getByLabel('Erlaubte Origins', { exact: true })).toBeVisible();
  await expect(page.getByText('Mit * sind Browser-Anfragen', { exact: false })).toBeVisible();
  await page.getByRole('button', { name: 'Platzhalter entfernen' }).click();
  await expect(page.getByText('Mit * sind Browser-Anfragen', { exact: false })).toHaveCount(0);
  expect(saved).toBeUndefined();
  await page.getByRole('button', { name: 'Sicherheitskonfiguration speichern' }).click();
  await expect(page.getByText('Starte ModBridge neu', { exact: false })).toBeVisible();
  expect(saved.cors_allowed_origins).toEqual(['https://panel.example.net:8443']);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
});

test('status links filter groups, combine with search and clear on mobile', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 800 });
  await mockApi(page);
  const failed = { ...proxies[0], id: 'offline', name: 'Navigator', status: 'Error', tags: ['Heating', 'constructor'] };
  await page.route('**/api/proxies', route => route.fulfill({ json: [...proxies, failed] }));
  await page.goto('/#/');
  await page.locator('.proxy-summary').getByRole('link', { name: /Fehler 1/ }).click();
  await expect(page.locator('.proxy-card:visible')).toHaveCount(1);
  await expect(page.locator('.proxy-card:visible')).toContainText('Navigator');
  await page.getByRole('searchbox').fill('meter');
  await expect(page.locator('.proxy-card:visible')).toHaveCount(0);
  await page.getByRole('button', { name: 'Filter löschen' }).click();
  await expect(page.locator('.proxy-summary [aria-current]')).toContainText('Gesamt');
  await page.getByRole('searchbox').fill('heating');
  await expect(page.locator('.proxy-card:visible')).toContainText('Navigator');
  await page.screenshot({ path: 'test-results/control-mobile.png', fullPage: true });
});

test('dashboard reset can be cancelled and error logs are filterable', async ({ page }) => {
  await mockApi(page);
  await page.route('**/api/proxies', route => route.fulfill({ json: [{ ...proxies[0], status: 'Error' }] }));
  const logs = ['ERROR', 'WARN', 'INFO'].map((level, i) => ({
    level, timestamp: '2026-12-22T21:07:04Z', proxy_id: i ? 'API' : 'a'.repeat(48), message: i ? 'Started' : 'Connection refused',
  }));
  await page.route('**/api/logs', route => route.fulfill({ json: logs }));
  await page.goto('/#/');
  await page.getByRole('button', { name: 'Layout zurücksetzen' }).click();
  await page.getByRole('button', { name: 'Abbrechen' }).click();
  await expect(page.locator('.widget-shell')).toHaveCount(1);
  await page.getByRole('button', { name: 'Fehler anzeigen' }).click();
  await expect(page.locator('.log-row')).toHaveCount(1);
  await expect(page.locator('.log-row')).toContainText('Connection refused');
  await page.getByRole('combobox', { name: 'Alle Quellen' }).selectOption('API');
  await expect(page.locator('.log-row')).toHaveCount(0);
  await page.getByRole('button', { name: 'Filter löschen' }).click();
  await expect(page.locator('.log-row')).toHaveCount(3);
  for (const width of [1440, 360]) {
    await page.setViewportSize({ width, height: 850 });
    await expect.poll(() => page.locator('.log-list').evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true);
    await page.screenshot({ path: 'test-results/logs-' + width + '.png', fullPage: true });
  }
});

test('pending stream is neutral, failed stream keeps polling, recovery clears warning', async ({ page }) => {
  await mockApi(page);
  await page.clock.install();
  await page.addInitScript(() => {
    window.EventSource = class extends EventTarget {
      constructor() { super(); window.stream = this; }
      close() {}
    };
  });
  let count = 10;
  await page.route('**/api/proxies', route => route.fulfill({ json: [{ ...proxies[0], requests: count }] }));
  await page.goto('/#/');
  const health = page.locator('.data-health');
  await expect(health).toContainText('Live-Updates starten');
  await expect(health).not.toHaveClass(/stale/);
  await page.evaluate(() => window.stream.onopen());
  await expect(health).toContainText('Live-Updates aktiv');
  count = 42;
  await page.clock.fastForward(15100);
  await expect(page.locator('.widget-shell')).toContainText('42');
  await page.evaluate(() => window.stream.onerror());
  await expect(health).toContainText('Abruf alle 15 s');
  count = 83;
  await page.clock.fastForward(15100);
  await expect(page.locator('.widget-shell')).toContainText('83');
  await expect(health).toHaveClass(/stale/);
  await page.evaluate(() => window.stream.onopen());
  await expect(health).toContainText('Live-Updates aktiv');
  await expect(health).not.toHaveClass(/stale/);
});
