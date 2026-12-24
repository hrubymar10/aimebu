// Usages -> Insights: the tab's own page (web/js/pages/usages/insights-page.js and insights-view.js), in Chromium,
// with fixtures for GET /api/usages/insights. Every section draws, a null token count reads "unknown", each chart
// has a table alternative, the range switch refetches with the new range and the browser zone, and the whole tab
// has loading, empty and error states. Part of `make test-ui`.
'use strict';
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { chromiumPath } = require('./chromium-path.cjs');
let puppeteer;
try { puppeteer = require('puppeteer-core'); } catch { puppeteer = require('/usr/local/lib/node_modules/puppeteer-core'); }

const root = path.join(__dirname, '..', 'web');
const importMap = /<script type="importmap">.*?<\/script>/s.exec(fs.readFileSync(path.join(root, 'index.html'), 'utf8'))[0];
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/reset.css"><link rel="stylesheet" href="/css/tokens.css"><link rel="stylesheet" href="/css/base.css"><link rel="stylesheet" href="/css/layout.css"><link rel="stylesheet" href="/css/components-v1.css"><link rel="stylesheet" href="/css/components-app.css"><link rel="stylesheet" href="/css/components-extra.css"><link rel="stylesheet" href="/css/themes.css"><link rel="stylesheet" href="/css/utilities.css">${importMap}</head>
<body><main id="host"></main></body></html>`;
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

const data = {
  range: '30d', tz: 'Europe/Prague', since: '2026-11-14T00:00:00Z', until: '2026-12-14T00:00:00Z', first_record: '2026-11-01T09:30:00Z',
  kpi: {
    cost: 123.45, tokens: 98765, tokens_cache_read: 40000, tokens_cache_write: 500, agent_seconds: 72000, cost_coverage: 'estimated', turns: 120, responses: 400,
    agents_at_once: { typical: 4, peak: 9, slot_minutes: 10, slots: 4320, active_slots: 55, leaders: { typical: 1, peak: 2 }, workers: { typical: 3, peak: 7 } },
    switches: { manual: null, automatic: 5, limit_stops: 1 },
    peak_weekly_quota: [{ tool: 'claude', account: 'main', percent: 87.5, observed: '2026-12-01T10:00:00Z' }],
    sessions: { worker: 12, reviewer: 2 }, partial: false, accounts_seen: 2, projects: 3,
  },
  daily_by_model: [
    { day: '2026-12-01', model: 'alpha', responses: 3, turns: 2, tokens: 150, tokens_in: 100, tokens_out: 50, tokens_cache_read: 300, tokens_cache_write: 20, cost: 1.2, agent_seconds: 1200 },
    { day: '2026-12-02', model: 'alpha', responses: 1, turns: 1, tokens: null, tokens_in: 40, tokens_out: 20, tokens_cache_read: 100, tokens_cache_write: null, cost: null, agent_seconds: null },
    { day: '2026-12-01', model: 'beta', responses: 1, turns: 1, tokens: 15, tokens_in: 10, tokens_out: 5, tokens_cache_read: 10, tokens_cache_write: null, cost: 0.5, agent_seconds: 60 },
  ],
  by_model: [
    { model: 'alpha', turns: 3, responses: 4, tokens_in: 100, tokens_out: 50, tokens_cache_read: 300, tokens_cache_write: 20, cost: 2, cost_estimated: false, cache_read_share: 0.75 },
    { model: 'beta', turns: 1, responses: 1, tokens_in: null, tokens_out: null, tokens_cache_read: null, tokens_cache_write: null, cost: 0.5, cost_estimated: true, cache_read_share: null },
  ],
  time_of_day: {
    hours: [{ hour: 0, cost: 0.2, responses: 1, turns: 1, tokens: 20, agent_seconds: 60 }, { hour: 19, cost: 1.1, responses: 2, turns: 2, tokens: 100, agent_seconds: 300 }],
    weekends: { cost: 1, responses: 5, share: 0.1 },
    weekday_evenings_nights: { cost: 5.5, responses: 20, share: 0.55 },
    weekday_working: { cost: 3.5, responses: 10, share: 0.35 },
  },
  switches_by_day: [{ day: '2026-12-01', automatic: 2, manual: null, limit_stops: 0 }],
  cost_by_account: [{ account: 'main', cost: 10 }],
  by_work: {
    by_project: [{ id: 'p1', label: 'proj', turns: 4, responses: 9, cost: 9 }],
    top_rooms: [{ id: 'r1', label: 'room', project_id: 'p1', turns: 2, responses: 4, cost: 4 }],
    by_role: [{ role: 'worker', responses: 6, sessions: 3, cost: 6, share: 0.6 }],
    sessions_by_role_harness: [{ role: 'leader', harness: 'codex', sessions: 2 }, { role: 'worker', harness: 'pi', sessions: 3 }],
    table: [{ role: 'worker', harness: 'pi', sessions: 3, agents: 2, workers: null, cost: 6 }],
  },
  quota: {
    available: true, samples: 3,
    // More windows than the old first-60 cut, spread over several days and two accounts: the chart must draw the whole range.
    windows: (() => {
      const windows = [];
      for (let day = 0; day < 31; day++) {
        const start = new Date(Date.UTC(2026, 10, 14 + day)).toISOString();
        windows.push({ tool: 'claude', account: 'main', start, end: start.replace('T00:00:00Z', 'T05:00:00Z'), session_peak: 80 + (day % 20), weekly_peak: 91.2, over_ninety_percent: day % 20 >= 10 });
        windows.push({ tool: 'claude', account: 'spare', start: start.replace('T00:00:00Z', 'T06:00:00Z'), end: start.replace('T00:00:00Z', 'T11:00:00Z'), session_peak: 40, weekly_peak: 40, over_ninety_percent: false });
      }
      return windows;
    })(),
    weekly_peak: [{ tool: 'claude', account: 'main', percent: 91.2, observed: '2026-12-01T10:00:00Z' }],
    windows_at_or_above_90_percent: 10,
  },
  by_harness: {
    codex: [{ model: 'gpt', sessions: 1, tokens_in: 10, tokens_cache_read: 5, tokens_out: 2, cost: 0.4, accounts: null }],
    pi_opencode: [{ harness: 'pi', model: 'glm', provider: 'vendor', sessions: 2, responses: 4, tokens: null, share_turns_without_tokens: 0.25 }],
  },
  gaps: [{ key: 'turns_without_tokens', label: 'Turns without token counts', count: 3 }],
};

async function main() {
  // Every seeded quota window has a session peak, so the chart's mark count must equal the whole list.
  const fixtureWindowCount = () => data.quota.windows.length;
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  // `answer` is what the mounted fetch resolves with; the panel is mounted with its own fetchInsights, so the test
  // controls the answer and its failure (a rejected promise is the error state). With `hold` every read stays in
  // flight until the test resolves or rejects it by index, and its AbortSignal is recorded (the signal's abort event
  // is noted, the promise is left alone so a late answer can prove it is dropped). `firstPaint` is the DOM right
  // after render, before an effect or an answer: a sync render is the tab's first paint.
  // `tz` is the zone the panel is given; `ownZone` renders the panel without a tz, so it picks the saved profile zone or the browser's; `zone` is the saved profile zone.
  const mount = async (answer, { reject = false, hold = false, tz = 'Europe/Prague', ownZone = false, zone = null } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html`);
    await rootedEvaluate(page, async (answer, reject, hold, tz, ownZone, zone) => {
      const { render, html } = await import('/js/ui.js');
      const { InsightsPanel } = await import('/js/pages/usages/insights-page.js');
      if (zone !== null) (await import('/js/time.js')).applyTimeSettings({ zone, hour12: '24' });
      window.__data = answer; window.__paths = []; window.__requests = []; window.__reject = reject; window.__hold = hold;
      const fetchInsights = (path, options = {}) => {
        window.__paths.push(path);
        const record = { path, signal: options.signal || null, aborted: false, resolve: null, reject: null };
        window.__requests.push(record);
        if (options.signal) options.signal.addEventListener('abort', () => { record.aborted = true; });
        if (window.__reject) return Promise.reject(new Error('the insights request failed'));
        if (!window.__hold) return Promise.resolve(window.__data);
        return new Promise((resolve, reject) => { record.resolve = value => resolve(value); record.reject = error => reject(error); });
      };
      const view = ownZone ? html`<${InsightsPanel} fetchInsights=${fetchInsights} />` : html`<${InsightsPanel} fetchInsights=${fetchInsights} tz=${tz} />`;
      render(view, document.querySelector('#host'));
      const panel = document.querySelector('.insights-panel');
      window.__firstPaint = { busy: panel ? panel.getAttribute('aria-busy') : null, loading: document.querySelector('.insights-loading')?.textContent || '', buttons: document.querySelectorAll('.insights-range-button').length };
    }, answer, reject, hold, tz, ownZone, zone);
    return page;
  };

  try {
    // The whole tab: every section, the figures and their table alternatives.
    {
      const page = await mount(data);
      await page.waitForFunction(() => document.querySelector('#insights-daily') && document.querySelector('#insights-gaps'));
      assert.deepEqual(await page.evaluate(() => window.__paths[0]), '/api/usages/insights?range=30d&tz=Europe%2FPrague', 'the first read is 30 days by default, with the browser zone as tz');
      const sections = await page.evaluate(() => ['daily', 'time', 'switches', 'kind', 'quota', 'codex', 'pi-opencode', 'gaps'].map(id => !!document.querySelector(`#insights-${id}`)));
      assert.deepEqual(sections, [true, true, true, true, true, true, true, true], 'each section is drawn');
      assert.match(await page.$eval('.insights-kpis', el => el.textContent), /98,765/, 'the KPI tiles open on Tokens, the default metric');
      assert.match(await page.$eval('.insights-kpis', el => el.textContent), /cached reads 40,000/, 'the tokens tile names the cached reads beside the total');
      assert.match(await page.$eval('.insights-kpis', el => el.textContent), /4 \/ 9/, 'the agents-at-once typical and peak are shown');
      // The null token count in beta's row is "unknown", never 0; alpha's reported counts are numbers.
      const beta = await page.evaluate(() => {
        const table = document.querySelector('#insights-daily details table');
        const row = [...table.tBodies[0].rows].find(row => row.cells[0].textContent === 'beta');
        return [...row.cells].map(cell => cell.textContent);
      });
      assert.equal(beta[2], 'unknown', 'a null input count is unknown');
      assert.equal(beta[5], 'unknown', 'a null output count is unknown');
      assert.notEqual(beta[2], '0', 'a null count is never 0');
      // Every chart has a table alternative inside <details>.
      await page.waitForFunction(() => document.querySelectorAll('.visual-plan-chart svg').length >= 4, { timeout: 10000 });
      const charts = await page.evaluate(() => document.querySelectorAll('.visual-plan-chart svg').length);
      const tables = await page.evaluate(() => document.querySelectorAll('details.insights-table-alt').length);
      assert.ok(charts >= 4, `the charts draw (${charts})`);
      assert.ok(tables >= 4, `each chart has a table alternative (${tables})`);
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('.visual-plan-chart svg')].map(svg => !!(svg.getAttribute('aria-label') || '').trim())).then(all => all.every(Boolean)), true, 'every chart carries an aria label');
      // The tooltip per bar segment: focusing a stacked-bar mark names its model and day.
      const tooltip = await page.evaluate(() => {
        const chart = document.querySelector('#insights-daily .visual-plan-chart');
        const mark = chart.querySelector('.visual-plan-chart-mark');
        mark.focus();
        return mark.getAttribute('aria-label');
      });
      assert.match(tooltip, /alpha/, 'a bar segment names its series and label');
      await page.waitForFunction(() => document.querySelector('#insights-daily .visual-plan-chart-tooltip'));
      // The metric switch: Tokens is the default, the switch redraws from the answer on the page and never refetches.
      const metrics = await page.evaluate(() => [...document.querySelectorAll('.insights-metric-button')].map(button => [button.textContent, button.getAttribute('aria-pressed')]));
      assert.deepEqual(metrics, [['Cost', 'false'], ['Tokens', 'true'], ['Turns', 'false'], ['Agent time', 'false']], 'the metric switch is drawn with Tokens active');
      assert.match(await page.$eval('#insights-daily', el => el.textContent), /Daily tokens by model/, 'the daily chart names the active metric');
      assert.match(await page.$eval('.insights-kpis', el => el.textContent), /98,765/, 'the tokens tile shows the answer\'s token figure');
      const pathsBeforeSwitch = await page.evaluate(() => window.__paths.length);
      await page.evaluate(() => [...document.querySelectorAll('.insights-metric-button')].find(button => button.textContent === 'Cost').click());
      await page.waitForFunction(() => document.querySelector('#insights-daily')?.textContent.includes('Daily cost by model'));
      assert.equal(await page.evaluate(() => window.__paths.length), pathsBeforeSwitch, 'a metric switch refetches nothing');
      assert.match(await page.$eval('.insights-kpis', el => el.textContent), /\$123\.45/, 'the value tile follows the switch');
      // The night hours are shaded and the quota chart carries the 100% line.
      assert.equal(await page.evaluate(() => document.querySelectorAll('#insights-time .visual-plan-chart-highlight').length), 12, '19:00-07:00 is shaded');
      const shade = await page.evaluate(() => getComputedStyle(document.querySelector('#insights-time .visual-plan-chart-highlight')).fill);
      assert.notEqual(shade, 'rgba(0, 0, 0, 0)', 'the night shading is drawn with a visible token, not an invisible background');
      assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector('#insights-time .visual-plan-chart')).overflowY), 'visible', 'the Insights chart keeps its legend on screen (no inner scroller)');
      const chatPlan = await page.evaluate(() => {
        const walk = rules => rules.flatMap(rule => { try { if (rule.cssRules && rule.cssRules.length) return walk([...rule.cssRules]); } catch { /* a sheet another origin owns */ } return [rule]; });
        const all = [...document.styleSheets].flatMap(sheet => { try { return walk([...sheet.cssRules]); } catch { return []; } });
        return all.filter(rule => rule.selectorText === '.visual-plan-chart-highlight').map(rule => rule.cssText).join('\n');
      });
      assert.match(chatPlan, /--bg-primary/, 'the chat visual plan\'s own highlight rule is untouched (still bg-primary at half opacity)');
      assert.equal(await page.evaluate(() => !!document.querySelector('#insights-quota .visual-plan-chart-reference-line')), true, 'the quota chart has the dashed 100% line');
      // The quota chart covers the whole range, one series per account, not the first 60 windows.
      assert.equal(await page.evaluate(() => document.querySelectorAll('#insights-quota .visual-plan-chart-mark').length), fixtureWindowCount(), 'every window with a peak is drawn');
      assert.equal(await page.evaluate(() => [...document.querySelectorAll('#insights-quota .visual-plan-chart-legend span')].length), 2, 'one series per account');
      // The gaps box is rendered from the API's list.
      assert.match(await page.$eval('#insights-gaps', el => el.textContent), /Turns without token counts \(3\)/);
      await page.close();
    }

    // Quota is the owner/admin's view: available:false hides those tiles and their table entirely.
    {
      const page = await mount({ ...data, quota: { ...data.quota, available: false } });
      await page.waitForFunction(() => document.querySelector('#insights-daily'));
      assert.equal(await page.evaluate(() => !!document.querySelector('#insights-quota')), false, 'quota is hidden when the API says it is not available');
      await page.close();
    }

    // The leader's first addition: the loading state is in the DOM at the first paint, before any answer, and the
    // range selector stays usable while a read is in flight (so a person can switch windows and abort it).
    {
      const page = await mount(data, { hold: true });
      const firstPaint = await page.evaluate(() => window.__firstPaint);
      assert.equal(firstPaint.busy, 'true', 'the panel is busy at first paint');
      assert.match(firstPaint.loading, /Loading insights/, 'the loading state is drawn before any answer');
      assert.equal(firstPaint.buttons, 3, 'the range selector is there at first paint');
      const enabled = await page.evaluate(() => [...document.querySelectorAll('.insights-range-button')].map(button => !button.disabled));
      assert.deepEqual(enabled, [true, true, true], 'the range buttons are not disabled while loading');
      assert.equal(await page.$eval('#insights-error', el => el.textContent.trim()), '', 'no error before the first answer');
      await page.close();
    }

    // The leader's second addition: switching the window aborts the in-flight read through its AbortSignal, and only
    // the last answer is drawn; a late answer to the aborted read is dropped.
    {
      const page = await mount(data, { hold: true });
      await page.waitForFunction(() => window.__requests.length === 1);
      assert.equal(await page.evaluate(() => window.__requests[0].path), '/api/usages/insights?range=30d&tz=Europe%2FPrague', 'the first read starts on 30 days');
      await page.evaluate(() => [...document.querySelectorAll('.insights-range-button')].find(button => button.textContent === 'Last 7 days').click());
      await page.waitForFunction(() => window.__requests.length === 2);
      assert.deepEqual(await page.evaluate(() => ({ aborted: window.__requests[0].aborted, first: window.__requests[0].path, second: window.__requests[1].path })),
        { aborted: true, first: '/api/usages/insights?range=30d&tz=Europe%2FPrague', second: '/api/usages/insights?range=7d&tz=Europe%2FPrague' }, 'a window switch aborts the in-flight read and asks for the new range');
      await page.evaluate(data => { window.__requests[1].resolve({ ...data, kpi: { ...data.kpi, cost: 77.77 } }); }, data);
      await page.waitForFunction(() => /\$77\.77/.test(document.querySelector('.insights-kpis')?.textContent || ''));
      await page.evaluate(data => { window.__requests[0].resolve({ ...data, kpi: { ...data.kpi, cost: 11.11 } }); }, data);
      await new Promise(resolve => setTimeout(resolve, 100));
      const shown = await page.$eval('.insights-kpis', el => el.textContent);
      assert.match(shown, /\$77\.77/, 'the last answer is drawn');
      assert.doesNotMatch(shown, /\$11\.11/, 'a late answer to the aborted read is dropped');
      assert.equal(await page.$eval('#insights-error', el => el.textContent.trim()), '', 'an aborted read is not an error');
      await page.close();
    }

    // The range switch asks again for the new range; the empty state keeps the selector so another range is reachable.
    {
      const page = await mount(data);
      await page.waitForFunction(() => document.querySelector('#insights-daily'));
      await page.evaluate(() => { window.__data = { kpi: { turns: 0, responses: 0, cost: 0 } }; });
      await page.evaluate(() => [...document.querySelectorAll('.insights-range-button')].find(button => button.textContent === 'Last 7 days').click());
      await page.waitForFunction(() => window.__paths.length === 2);
      assert.equal(await page.evaluate(() => window.__paths[1]), '/api/usages/insights?range=7d&tz=Europe%2FPrague', 'the new range and the zone ride the second read');
      await page.waitForFunction(() => document.querySelector('.insights-empty-wrap'));
      assert.equal(await page.evaluate(() => document.querySelectorAll('.insights-range-button').length), 3, 'the range selector stays with the empty state');
      await page.close();
    }

    // A failed read says so and offers a retry.
    {
      const page = await mount(data, { reject: true });
      await page.waitForFunction(() => document.querySelector('#insights-error')?.textContent.trim());
      assert.match(await page.$eval('#insights-error', el => el.textContent), /the insights request failed/);
      assert.equal(await page.evaluate(() => !!document.querySelector('.insights-range-button')), true, 'the selector is still there after an error');
      await page.close();
    }

    // High contrast: the tab draws with the theme's tokens, so the tables and the cards keep a visible rule.
    {
      const page = await mount(data);
      await page.waitForFunction(() => document.querySelector('#insights-daily'));
      await page.evaluate(() => { document.documentElement.dataset.theme = 'high-contrast-dark'; });
      const colors = await page.evaluate(() => {
        const cell = document.querySelector('#insights-daily .insights-table td');
        const kpi = document.querySelector('.insights-kpi');
        return { text: getComputedStyle(cell).color, border: getComputedStyle(cell).borderBottomColor, kpiBorder: getComputedStyle(kpi).borderTopColor, kpiBackground: getComputedStyle(kpi).backgroundColor };
      });
      assert.notEqual(colors.border, 'rgba(0, 0, 0, 0)', 'the high-contrast table keeps its rule');
      assert.notEqual(colors.kpiBorder, 'rgba(0, 0, 0, 0)', 'the high-contrast KPI card keeps its outline');
      assert.equal(colors.text, 'rgb(255, 255, 255)', 'the high-contrast theme text is the theme\'s white');
      assert.equal(colors.kpiBackground, 'rgb(0, 0, 0)', 'the high-contrast tab keeps the theme\'s black background');
      await page.close();
    }

    // The metric choice is remembered per person like the theme is: a saved choice is read at mount, and a switch in
    // one panel is what the next mount of the same person opens with. It never refetches.
    {
      const page = await mount(data);
      await page.waitForFunction(() => document.querySelector('#insights-daily'));
      await page.evaluate(() => [...document.querySelectorAll('.insights-metric-button')].find(button => button.textContent === 'Agent time').click());
      await page.waitForFunction(() => document.querySelector('#insights-daily')?.textContent.includes('Daily agent time (s) by model'));
      await page.close();
      const page2 = await mount(data);
      await page2.waitForFunction(() => document.querySelector('#insights-daily'));
      assert.match(await page2.$eval('#insights-daily', el => el.textContent), /Daily agent time \(s\) by model/, 'the saved metric choice is what the next mount opens with');
      assert.equal(await page2.evaluate(() => window.__paths.length), 1, 'restoring the saved metric refetches nothing');
      await page2.evaluate(() => [...document.querySelectorAll('.insights-metric-button')].find(button => button.textContent === 'Tokens').click());
      await page2.waitForFunction(() => document.querySelector('#insights-daily')?.textContent.includes('Daily tokens by model'));
      await page2.close();
    }
    // High-contrast-dark: the night shading keeps a visible token of its own there too.
    {
      const page = await mount(data);
      await page.waitForFunction(() => document.querySelector('#insights-time .visual-plan-chart-highlight'));
      await page.evaluate(() => { document.documentElement.dataset.theme = 'high-contrast-dark'; });
      const hc = await page.evaluate(() => getComputedStyle(document.querySelector('#insights-time .visual-plan-chart-highlight')).fill);
      assert.notEqual(hc, 'rgba(0, 0, 0, 0)', 'the high-contrast-dark night shading stays visible');
      assert.notEqual(hc, 'rgb(0, 0, 0)', 'the high-contrast-dark night shading is not the black panel itself');
      await page.close();
    }

    // The zone the figures are bucketed in: the person's saved profile zone when one is saved, the browser's zone only when none is.
    {
      const page = await mount(data, { ownZone: true, zone: 'America/New_York' });
      await page.waitForFunction(() => window.__paths.length > 0);
      assert.equal(await page.evaluate(() => window.__paths[0]), '/api/usages/insights?range=30d&tz=America%2FNew_York', 'the saved profile zone is sent as tz');
      await page.close();
    }
    {
      const page = await mount(data, { ownZone: true, zone: '' });
      await page.waitForFunction(() => window.__paths.length > 0);
      const browserZone = await page.evaluate(() => Intl.DateTimeFormat().resolvedOptions().timeZone);
      assert.equal(await page.evaluate(() => window.__paths[0]), `/api/usages/insights?range=30d&tz=${encodeURIComponent(browserZone)}`, 'with no saved zone, the browser zone is sent as tz');
      await page.close();
    }

    // Table and KPI fixes: column choices, wrapping, compact cells, phone cards, share text, labels and gap notes.
    {
      const clone = value => JSON.parse(JSON.stringify(value));
      const tables = clone(data);
      tables.kpi.accounts_seen = 0;
      tables.kpi.cost_coverage = 'partial';
      tables.kpi.switches = { manual: null, automatic: 15, limit_stops: 4 };
      tables.by_work.top_rooms = [{ id: 'r1', label: `room-${'abcdefghijklmnopqrstuvwxyz0123456789'.repeat(4)}`, project_id: 'p1', turns: 2, responses: 4, tokens: 1234567, cost: 4 }];
      tables.by_work.by_role = [{ role: 'worker', responses: 6, sessions: 3, tokens: 1234567, cost: 6, share: 0.0004 }];
      tables.by_work.table = [{ role: 'leader', harness: 'pi', sessions: 3, agents: 2, workers: 3, tokens: 100, cost: 6 }];
      tables.by_harness.codex = [{ model: 'gpt', sessions: 1, responses: 7, tokens_in: 10, tokens_cache_read: 5, tokens_out: 2, cost: null, accounts: null }];
      tables.by_harness.pi_opencode = [{ harness: 'pi', model: 'glm', provider: 'vendor', sessions: 2, responses: 4, tokens: 1234567, share_turns_without_tokens: 0.25 }];
      tables.gaps = [...data.gaps, { key: 'responses_without_cost', label: 'Responses without a cost', count: 207 }, { key: 'models_without_price', label: 'Models without a price', count: 10 }];
      const failures = [];
      const check = async (label, fn) => { try { await fn(); } catch (error) { failures.push(`${label}: ${error.message}`); } };
      const part = (problems, fn) => { try { fn(); } catch (error) { problems.push(error.message); } };
      const tableData = (page, caption) => page.evaluate(caption => {
        const table = [...document.querySelectorAll('.insights-table')].find(table => table.caption?.textContent === caption);
        if (!table) return null;
        const wrap = table.closest('.insights-table-wrap');
        return {
          headers: [...(table.tHead?.rows?.[0]?.cells || [])].map(cell => cell.textContent),
          rows: [...table.tBodies[0].rows].map(row => [...row.cells].map(cell => ({
            text: cell.textContent, title: cell.title, label: cell.dataset.label || '', align: getComputedStyle(cell).textAlign, whiteSpace: getComputedStyle(cell).whiteSpace,
            scrollWidth: cell.scrollWidth, clientWidth: cell.clientWidth,
          }))),
          overflow: wrap ? wrap.scrollWidth - wrap.clientWidth : 0,
        };
      }, caption);
      const cards = page => page.evaluate(() => [...document.querySelectorAll('.insights-kpi')].map(card => ({ label: card.querySelector('dt')?.textContent || '', text: card.querySelector('dd')?.textContent || '' })));
      const page = await mount(tables);
      await page.waitForFunction(() => document.querySelector('#insights-kind') && document.querySelector('#insights-codex') && document.querySelector('#insights-gaps'));
      try {
        await check('B4 top rooms', async () => {
          const table = await tableData(page, 'Top rooms by tokens');
          const problems = [];
          part(problems, () => assert.ok(table, 'top rooms table is missing'));
          if (table) {
            part(problems, () => assert.deepEqual(table.headers, ['Room', 'Tokens', 'Turns', 'Responses']));
            part(problems, () => assert.equal(table.rows[0][0].whiteSpace, 'normal', 'long room name wraps'));
            part(problems, () => assert.ok(table.rows[0][0].scrollWidth <= table.rows[0][0].clientWidth + 1, `room cell overflows: ${table.rows[0][0].scrollWidth} > ${table.rows[0][0].clientWidth}`));
            part(problems, () => assert.ok(table.overflow <= 1, `top rooms table scrolls sideways by ${table.overflow}px`));
          }
          if (problems.length) throw new Error(problems.join(' | '));
        });
        await check('B5 pi and opencode table', async () => {
          const table = await tableData(page, 'pi and opencode');
          const problems = [];
          part(problems, () => assert.ok(table, 'pi and opencode table is missing'));
          if (table) {
            part(problems, () => assert.deepEqual(table.headers, ['Harness', 'Model', 'Sessions', 'Responses', 'Tokens (incl. cached)', 'Turns without tokens']));
            const row = table.rows[0];
            part(problems, () => assert.equal(row[4].text, '1.2M', 'large token cell is compact'));
            part(problems, () => assert.equal(row[4].title, '1,234,567', 'compact token cell keeps the full value in its title'));
            for (const index of [2, 3, 4, 5]) part(problems, () => assert.equal(row[index].align, 'right', `numeric column ${index} is right-aligned`));
          }
          if (problems.length) throw new Error(problems.join(' | '));
        });
        await check('B6 codex table', async () => {
          const table = await tableData(page, 'Codex');
          const problems = [];
          part(problems, () => assert.ok(table, 'Codex table is missing'));
          if (table) {
            part(problems, () => assert.deepEqual(table.headers, ['Model', 'Sessions', 'Responses', 'Input', 'Cached', 'Output', 'Value']));
            part(problems, () => assert.equal(table.rows[0][6].text, 'no price', 'an unpriced codex row says no price'));
          }
          if (problems.length) throw new Error(problems.join(' | '));
        });
        await check('B8 role table', async () => {
          const table = await tableData(page, 'Sessions, agents and work by role and harness');
          const problems = [];
          part(problems, () => assert.ok(table, 'role table is missing'));
          if (table) part(problems, () => assert.deepEqual(table.headers, ['Role', 'Harness', 'Sessions', 'Agents', 'Tokens']));
          if (problems.length) throw new Error(problems.join(' | '));
        });
        await check('B9 tiny share', async () => {
          const table = await tableData(page, 'Tokens share by role');
          const problems = [];
          part(problems, () => assert.ok(table, 'role share table is missing'));
          if (table) part(problems, () => assert.equal(table.rows[0][4].text, '<0.1%', 'a tiny positive share is not 0.0%'));
          if (problems.length) throw new Error(problems.join(' | '));
        });
        await check('D15 automatic switches', async () => {
          const all = await cards(page);
          const card = all.find(card => card.label === 'Automatic account switches');
          const problems = [];
          if (!card) problems.push(`card missing; labels: ${all.map(card => card.label).join(', ')}`);
          else {
            part(problems, () => assert.ok(card.text.includes('15 · limit stops 4'), `actual: ${card.text}`));
            part(problems, () => assert.doesNotMatch(card.text, /unknown/, `actual: ${card.text}`));
            part(problems, () => assert.ok(card.text.includes('manual switches are not recorded'), `actual: ${card.text}`));
          }
          if (problems.length) throw new Error(problems.join(' | '));
        });
        await check('D17/F25 KPI labels', async () => {
          const all = await cards(page);
          const problems = [];
          const turns = all.find(card => card.label === 'Turns / responses');
          if (!turns) problems.push(`turns card missing; labels: ${all.map(card => card.label).join(', ')}`);
          else {
            part(problems, () => assert.ok(turns.text.includes('accounts with a weekly quota reading 0'), `actual: ${turns.text}`));
            part(problems, () => assert.ok(turns.text.includes('projects with usage 3'), `actual: ${turns.text}`));
          }
          const agents = all.find(card => card.label === 'Agents at once (median / peak)');
          if (!agents) problems.push(`agents card missing; labels: ${all.map(card => card.label).join(', ')}`);
          else {
            part(problems, () => assert.ok(agents.text.includes('median over busy 10-minute slots'), `actual: ${agents.text}`));
            part(problems, () => assert.ok(agents.text.includes('leaders 1 / 2'), `actual: ${agents.text}`));
            part(problems, () => assert.ok(agents.text.includes('non-leaders 3 / 7'), `actual: ${agents.text}`));
            part(problems, () => assert.doesNotMatch(agents.text, /workers/, `actual: ${agents.text}`));
          }
          if (problems.length) throw new Error(problems.join(' | '));
        });
        await check('D18 bracketed gap counts', async () => {
          const text = await page.$eval('#insights-gaps', el => el.textContent);
          const problems = [];
          part(problems, () => assert.ok(text.includes('A number in brackets is how many rows in the range the gap counts'), `actual: ${text}`));
          part(problems, () => assert.ok(text.includes('Turns without token counts (3)'), `actual: ${text}`));
          if (problems.length) throw new Error(problems.join(' | '));
        });
        await check('D16 cost coverage gaps', async () => {
          await page.evaluate(() => [...document.querySelectorAll('.insights-metric-button')].find(button => button.textContent === 'Cost').click());
          await page.waitForFunction(() => document.querySelector('#insights-daily')?.textContent.includes('Daily cost by model'));
          const all = await cards(page);
          const tile = all.find(card => card.label === 'Cost at list prices');
          const problems = [];
          if (!tile) problems.push(`cost tile missing; labels: ${all.map(card => card.label).join(', ')}`);
          else {
            part(problems, () => assert.ok(tile.text.includes('list prices, partial: 207 responses unpriced, 10 models without a price'), `actual: ${tile.text}`));
          }
          if (problems.length) throw new Error(problems.join(' | '));
        });
      } finally {
        await page.evaluate(() => [...document.querySelectorAll('.insights-metric-button')].find(button => button.textContent === 'Tokens')?.click());
        await page.close();
      }

      const phone = clone(tables);
      phone.kpi.accounts_seen = null;
      phone.kpi.projects = 1;
      const phonePage = await mount(phone);
      await phonePage.setViewport({ width: 390, height: 844 });
      await phonePage.waitForFunction(() => document.querySelector('#insights-kind'));
      try {
        await check('F25 accounts unknown', async () => {
          const all = await cards(phonePage);
          const tile = all.find(card => card.label === 'Turns / responses');
          const problems = [];
          if (!tile) problems.push(`turns card missing; labels: ${all.map(card => card.label).join(', ')}`);
          else {
            part(problems, () => assert.ok(tile.text.includes('accounts with a weekly quota reading unknown'), `actual: ${tile.text}`));
            part(problems, () => assert.ok(tile.text.includes('projects with usage 1'), `actual: ${tile.text}`));
          }
          if (problems.length) throw new Error(problems.join(' | '));
        });
        await check('B7 phone tables', async () => {
          const layout = await phonePage.evaluate(() => {
            document.querySelectorAll('details.insights-table-alt').forEach(details => { details.open = true; });
            const tables = [...document.querySelectorAll('.insights-table')];
            const overflow = tables.map(table => {
              const wrap = table.closest('.insights-table-wrap');
              return { caption: table.caption?.textContent || '', pixels: wrap ? wrap.scrollWidth - wrap.clientWidth : 0 };
            }).filter(item => item.pixels > 1);
            const rooms = tables.find(table => table.caption?.textContent === 'Top rooms by tokens');
            const row = rooms?.tBodies[0]?.rows?.[0];
            const cells = row ? [...row.cells] : [];
            const box = cell => { const rect = cell.getBoundingClientRect(); return { top: Math.round(rect.top), bottom: Math.round(rect.bottom), left: Math.round(rect.left), right: Math.round(rect.right) }; };
            return {
              overflow,
              document: document.documentElement.scrollWidth - window.innerWidth,
              cells: cells.map(cell => ({ className: cell.className, text: cell.textContent, label: cell.dataset.label || '', box: box(cell) })),
            };
          });
          const problems = [];
          part(problems, () => assert.deepEqual(layout.overflow, [], 'an Insights table scrolls sideways on a phone'));
          part(problems, () => assert.ok(layout.document <= 1, `the page scrolls sideways by ${layout.document}px`));
          part(problems, () => assert.equal(layout.cells.length, 4, 'the top rooms table keeps all four cells'));
          if (layout.cells.length === 4) {
            const [identity, primary, turns, responses] = layout.cells;
            part(problems, () => assert.match(identity.className, /is-identity/));
            part(problems, () => assert.match(primary.className, /is-primary/));
            part(problems, () => assert.ok(Math.abs(identity.box.top - primary.box.top) <= 4, `identity and primary are not on one line: ${identity.box.top} vs ${primary.box.top}`));
            part(problems, () => assert.ok(turns.box.top > primary.box.top + 4, `Turns is not below the primary metric: ${turns.box.top} vs ${primary.box.top}`));
            part(problems, () => assert.ok(responses.box.top > primary.box.top + 4, `Responses is not below the primary metric: ${responses.box.top} vs ${primary.box.top}`));
            part(problems, () => assert.equal(turns.label, 'Turns'));
            part(problems, () => assert.equal(responses.label, 'Responses'));
          }
          if (problems.length) throw new Error(problems.join(' | '));
        });
      } finally {
        await phonePage.close();
      }
      assert.deepEqual(failures, [], `the table and KPI fixes have failures: ${failures.join(' || ')}`);
    }

    // ==== Worker B (charts, layout and phone): the assertions below are appended per item and owned here; the blocks above are not mine. ====

    // A1: the Insights charts are not capped at 320px with their own scrollbar: the figure grows with its legend (two
    // rows of series names stay readable) and the tab's own scroll carries it. The chat plan charts keep the capped,
    // scrolling figure; this is scoped to .insights.
    {
      const wide = { ...data, daily_by_model: Array.from({ length: 8 }, (_, index) => ({ day: '2026-12-01', model: `model-${index}`, responses: 1, turns: 1, tokens: 10, tokens_in: 10, tokens_out: 5, tokens_cache_read: null, tokens_cache_write: null, cost: 1, agent_seconds: 30 })) };
      const page = await mount(wide);
      await page.waitForFunction(() => document.querySelector('#insights-daily .visual-plan-chart-legend'));
      const layout = await page.evaluate(() => {
        const figure = document.querySelector('#insights-daily .visual-plan-chart');
        const style = getComputedStyle(figure);
        const legend = figure.querySelector('.visual-plan-chart-legend');
        return { maxHeight: style.maxHeight, overflowY: style.overflowY, height: figure.getBoundingClientRect().height,
          clipped: figure.scrollHeight > figure.clientHeight, legendOverhang: legend.getBoundingClientRect().bottom - figure.getBoundingClientRect().bottom };
      });
      assert.equal(layout.maxHeight, 'none', 'the Insights chart is not capped at 320px');
      assert.equal(layout.overflowY, 'visible', 'the Insights chart has no inner vertical scroller to trap the wheel and the swipe');
      assert.equal(layout.clipped, false, 'the Insights figure does not clip its own content');
      assert.ok(layout.height > 290, `the figure grows with its legend instead of scrolling (${layout.height}px)`);
      assert.ok(layout.legendOverhang <= 0.5, `the second legend row is visible, not clipped (${layout.legendOverhang}px overhang)`);
      await page.close();
    }

    // A3: the x ticks never overlap, also on a phone where a ten-character date is wider than the old 90px tick
    // budget, and the always-drawn last label cannot sit on the regular tick before it.
    {
      const page = await mount(data);
      await page.setViewport({ width: 360, height: 800 });
      await page.waitForFunction(() => document.querySelector('#insights-quota .visual-plan-chart svg')?.getAttribute('width') === '360', undefined, { timeout: 5000 });
      const worst = await page.evaluate(() => {
        const ticks = [...document.querySelectorAll('#insights-quota .visual-plan-chart-x-tick')].map(node => node.getBoundingClientRect());
        ticks.sort((a, b) => a.left - b.left);
        let worst = 0;
        for (let index = 1; index < ticks.length; index++) worst = Math.max(worst, ticks[index - 1].right - ticks[index].left);
        return worst;
      });
      assert.ok(worst <= 0, `the quota chart's x ticks do not overlap at phone width (worst ${worst}px)`);
      await page.close();
    }

    // C10/C11: a day without a reading is an empty slot — no bar at all, kept apart from a reported zero, which
    // still draws its one-pixel mark. The switches chart's axis is the whole range and its title names the peak.
    {
      const gapped = { ...data,
        since: '2026-11-30T00:00:00Z', until: '2026-12-03T00:00:00Z',
        switches_by_day: [
          { day: '2026-12-01', automatic: 2, manual: null, limit_stops: 1 },
          { day: '2026-12-02', automatic: null, manual: null, limit_stops: 1 },
        ],
        quota: { ...data.quota, windows: [
          { tool: 'claude', account: 'main', start: '2026-12-01T10:00:00Z', end: '2026-12-01T15:00:00Z', session_peak: 80, weekly_peak: 80, over_ninety_percent: false },
        ] } };
      const page = await mount(gapped);
      await page.waitForFunction(() => document.querySelector('#insights-quota .visual-plan-chart svg') && document.querySelector('#insights-switches .visual-plan-chart svg'));
      const drawn = await page.evaluate(selector => [...document.querySelectorAll(`${selector} .visual-plan-chart-mark`)].map(node => Math.round(node.getBoundingClientRect().height)), '#insights-switches');
      // The switches axis is the four days of the range: automatic has a hole on Dec 2 and the empty days draw
      // nothing, limit stops keeps its two reported figures, so three marks; the title names the peak day.
      assert.deepEqual(drawn.length, 3, 'the switches chart draws a mark per reported figure, the days without one left empty');
      assert.match(await page.evaluate(() => document.querySelector('#insights-switches .visual-plan-chart figcaption')?.textContent || ''), /, peak /, 'the switches title names the peak day');
      // The quota axis is the four days of the range with one window: one real mark, the days without a window
      // draw nothing instead of a one-pixel bar at the baseline that reads as 0%.
      const quotaMarks = await page.evaluate(selector => [...document.querySelectorAll(`${selector} .visual-plan-chart-mark`)].map(node => Math.round(node.getBoundingClientRect().height)), '#insights-quota');
      assert.deepEqual(quotaMarks.length, 1, 'the quota chart draws a mark per reading, a day without one stays a hole');
      assert.ok(quotaMarks.every(height => height > 2), 'no quota mark is a baseline hairline');
      const quotaText = await page.evaluate(() => document.querySelector('#insights-quota .visual-plan-chart').textContent);
      assert.ok(/4 labels/.test(quotaText) && quotaText.includes('Dec 3'), `the quota axis covers the whole range, in short day labels: ${quotaText}`);
      await page.close();
    }

    // C12: the hour chart names the zone its 24-hour hours are counted in.
    {
      const page = await mount(data);
      await page.waitForFunction(() => document.querySelector('#insights-time .visual-plan-chart figcaption'));
      const title = await page.evaluate(() => document.querySelector('#insights-time .visual-plan-chart figcaption')?.textContent || '');
      assert.match(title, /\(Europe\/Prague\)/, 'the hour chart names the zone its hours are counted in');
      await page.close();
    }

    // E21/E22: on a phone the touch targets are 44px tall, the key figures are two short cards per row, and a chart
    // too narrow to spare words for its y-axis title drops the title (the ticks keep the unit) and gives it back on
    // a wide screen.
    {
      const page = await mount(data);
      await page.setViewport({ width: 360, height: 800 });
      await page.waitForFunction(() => document.querySelector('.insights-range-button') && document.querySelector('.insights-kpi') && document.querySelector('.visual-plan-chart svg'));
      await page.waitForFunction(() => document.querySelector('.visual-plan-chart svg')?.getAttribute('width') === '360', undefined, { timeout: 5000 });
      const phone = await page.evaluate(() => {
        const height = node => node.getBoundingClientRect().height;
        const buttons = [...document.querySelectorAll('.insights-range-button')].map(height);
        const summaries = [...document.querySelectorAll('.insights-table-alt summary')].map(height);
        const cards = [...document.querySelectorAll('.insights-kpi')].map(node => Math.round(node.getBoundingClientRect().top));
        const yLabels = [...document.querySelectorAll('.visual-plan-chart-axis-label')].filter(node => (node.getAttribute('transform') || '').startsWith('translate(16')).length;
        return { buttonMin: Math.min(...buttons), summaryMin: Math.min(...summaries), twoUp: cards.length > 1 && cards[0] === cards[1], yLabels };
      });
      assert.ok(phone.buttonMin >= 44, `the range buttons are 44px touch targets (min ${phone.buttonMin}px)`);
      assert.ok(phone.summaryMin >= 44, `the table toggles are 44px touch targets (min ${phone.summaryMin}px)`);
      assert.ok(phone.twoUp, 'the key figures are two cards per row on the phone');
      assert.deepEqual(phone.yLabels, 0, 'a chart too narrow for its y-axis title drops the title');
      await page.setViewport({ width: 1000, height: 800 });
      await page.waitForFunction(() => document.querySelector('.visual-plan-chart svg')?.getAttribute('width') === '640', undefined, { timeout: 5000 });
      await page.close();
    }

    // F26: a range change keeps the old pill lit until its answer lands — the figures on screen belong to the lit
    // range, never to the one still loading.
    {
      const page = await mount(data, { hold: true });
      await page.waitForFunction(() => window.__requests.length === 1);
      await page.evaluate(() => [...document.querySelectorAll('.insights-range-button')].find(button => button.textContent === 'Last 90 days').click());
      await page.waitForFunction(() => window.__requests.length === 2);
      const held = await page.evaluate(() => [...document.querySelectorAll('.insights-range-button')].map(button => button.getAttribute('aria-pressed')));
      assert.deepEqual(held, ['false', 'true', 'false'], 'while the new range loads, the old range keeps the highlight');
      await page.evaluate(answer => { window.__requests[1].resolve(answer); }, data);
      await page.waitForFunction(() => [...document.querySelectorAll('.insights-range-button')].find(button => button.textContent === 'Last 90 days')?.getAttribute('aria-pressed') === 'true', undefined, { timeout: 5000 });
      await page.close();
    }

    // The Usage tab list moves the selection with the keys the app's other tab lists answer — Left and
    // Right walk the two tabs round, Home and End jump to the ends, and focus follows the selection.
    {
      const page = await browser.newPage();
      await gotoPage(page, `${origin}/fixture.html`);
      await page.evaluate(answer => {
        window.fetch = () => Promise.resolve(new Response(JSON.stringify(answer), { status: 200, headers: { 'Content-Type': 'application/json' } }));
      }, data);
      await rootedEvaluate(page, async () => {
        const { render, html } = await import('/js/ui.js');
        const { UsagePage } = await import('/js/pages/usage/usage-page.js');
        render(html`<${UsagePage} page=${{ userID: '' }} />`, document.querySelector('#host'));
      });
      await page.waitForFunction(() => document.querySelector('.usages-tabs [role=tab]'));
      const state = () => page.evaluate(() => [...document.querySelectorAll('.usages-tabs [role=tab]')].map(tab => `${tab.id}:${tab.getAttribute('aria-selected')}:${tab.tabIndex}:${document.activeElement === tab ? 'focus' : '-'}`).join(' '));
      await page.evaluate(() => document.querySelector('#usage-tab-usage').focus());
      assert.match(await state(), /usage-tab-usage:true:0:focus/, 'the Usage tab starts selected, the only tab in the tab order');
      await page.keyboard.press('ArrowRight');
      assert.match(await state(), /usage-tab-insights:true:0:focus/, 'ArrowRight moves the selection and the focus to Insights');
      await page.keyboard.press('ArrowRight');
      assert.match(await state(), /usage-tab-usage:true:0:focus/, 'ArrowRight wraps round to Usage');
      await page.keyboard.press('ArrowLeft');
      assert.match(await state(), /usage-tab-insights:true:0:focus/, 'ArrowLeft walks back to Insights');
      await page.keyboard.press('End');
      assert.match(await state(), /usage-tab-insights:true:0:focus/, 'End jumps to the last tab');
      await page.keyboard.press('Home');
      assert.match(await state(), /usage-tab-usage:true:0:focus/, 'Home jumps to the first tab');
      await page.close();
    }

    // A2: one visible heading per section — the daily chart's figcaption repeated its section h4 word for word, the
    // details tables repeated their summaries, and the harness tables' captions repeated their h4. The chart keeps
    // its accessible name.
    {
      const page = await mount(data);
      await page.waitForFunction(() => document.querySelector('#insights-daily .visual-plan-chart svg') && document.querySelector('#insights-codex table') && document.querySelector('#insights-time .visual-plan-chart svg'));
      const headings = await page.evaluate(() => ({
        dailyHeading: document.querySelector('#insights-daily h4')?.textContent || '',
        dailyFigcaption: document.querySelector('#insights-daily .visual-plan-chart figcaption')?.textContent || null,
        dailyAria: document.querySelector('#insights-daily .visual-plan-chart svg')?.getAttribute('aria-label') || '',
        dailyTableCaption: document.querySelector('#insights-daily details table caption')?.textContent || null,
        codexHeading: document.querySelector('#insights-codex h4')?.textContent || null,
        codexCaption: document.querySelector('#insights-codex table caption')?.textContent || null,
        codexNamedBy: document.querySelector('#insights-codex')?.getAttribute('aria-labelledby') || '',
        codexCaptionId: document.querySelector('#insights-codex table caption')?.id || '',
        timeFigcaption: document.querySelector('#insights-time .visual-plan-chart figcaption')?.textContent || null,
      }));
      assert.equal(headings.dailyFigcaption, null, 'the daily chart does not print its section heading again as a figcaption');
      assert.match(headings.dailyAria, /Daily/, 'the daily chart keeps its accessible name');
      assert.equal(headings.dailyTableCaption, null, 'the daily table does not repeat its summary as a caption');
      assert.equal(headings.codexHeading, null, 'the Codex section has no h4 beside its caption');
      assert.equal(headings.codexCaption, 'Codex', 'the Codex caption is the section one visible heading');
      assert.equal(headings.codexNamedBy, headings.codexCaptionId, 'the accessible name is the caption');
      assert.match(headings.timeFigcaption || '', /\(Europe\/Prague\)/, 'a chart whose caption adds information keeps it');
      await page.close();
    }

    // E19: the series colours are categorical only — no series draws in a text colour that reads as disabled.
    {
      const many = { ...data, by_work: { ...data.by_work, sessions_by_role_harness: [
        { role: 'worker', harness: 'pi', sessions: 100 }, { role: 'worker', harness: 'codex', sessions: 90 },
        { role: 'reviewer', harness: 'pi', sessions: 80 }, { role: 'reviewer', harness: 'codex', sessions: 70 },
        { role: 'leader', harness: 'pi', sessions: 60 }, { role: 'leader', harness: 'codex', sessions: 50 },
        { role: 'auditor', harness: 'pi', sessions: 40 }, { role: 'auditor', harness: 'codex', sessions: 30 },
        { role: 'observer', harness: 'pi', sessions: 20 }, { role: 'observer', harness: 'codex', sessions: 10 },
        { role: 'helper', harness: 'pi', sessions: 5 }, { role: 'helper', harness: 'codex', sessions: 5 },
      ] } };
      const page = await mount(many);
      await page.waitForFunction(() => document.querySelectorAll('#insights-kind .visual-plan-chart-legend i').length >= 6);
      const colours = await page.evaluate(() => {
        const fills = [...document.querySelectorAll('#insights-kind .visual-plan-chart-legend i')].map(node => getComputedStyle(node).backgroundColor);
        const textPrimary = getComputedStyle(document.documentElement).getPropertyValue('--text-primary').trim();
        const textSecondary = getComputedStyle(document.documentElement).getPropertyValue('--text-secondary').trim();
        return { fills, textPrimary, textSecondary };
      });
      const rgb = hex => `rgb(${hex.match(/\w\w/g).slice(0, 3).map(pair => parseInt(pair, 16)).join(', ')})`;
      assert.ok(!colours.fills.includes(rgb(colours.textPrimary)) && !colours.fills.includes(rgb(colours.textSecondary)), 'no series draws in a text colour');
      await page.close();
    }

    // E20: under high contrast the grid sits below the series' brightness and the main series carries a dashed
    // outline as its pattern; a sliver role folds into Other instead of drawing a hairline.
    {
      const slivered = { ...data, by_work: { ...data.by_work, sessions_by_role_harness: [
        { role: 'worker', harness: 'pi', sessions: 500 },
        { role: 'leader', harness: 'pi', sessions: 100 },
        { role: 'reviewer', harness: 'pi', sessions: 8 },
      ] } };
      const page = await mount(slivered);
      await page.waitForFunction(() => document.querySelector('#insights-kind .visual-plan-chart svg'));
      const series = await page.evaluate(() => [...document.querySelectorAll('#insights-kind .visual-plan-chart-legend span')].map(node => node.textContent));
      assert.deepEqual(series, ['worker', 'leader', 'Other'], 'a sliver role folds into Other in the drawn chart');
      await page.evaluate(() => { document.documentElement.dataset.theme = 'high-contrast-dark'; });
      const hc = await page.evaluate(() => ({
        grid: getComputedStyle(document.querySelector('#insights-kind .visual-plan-chart-grid')).stroke,
        dash: getComputedStyle(document.querySelector('#insights-kind .visual-plan-chart-series-0')).strokeDasharray,
        border: getComputedStyle(document.documentElement).getPropertyValue('--border').trim(),
      }));
      const rgb = hex => `rgb(${hex.match(/\w\w/g).slice(0, 3).map(pair => parseInt(pair, 16)).join(', ')})`;
      assert.notEqual(hc.grid, rgb(hc.border), 'the high-contrast grid is no longer at the border brightness');
      assert.notEqual(hc.dash, 'none', 'the main series carries a dashed pattern under high contrast');
      await page.evaluate(() => { document.documentElement.dataset.theme = 'light'; });
      assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector('#insights-kind .visual-plan-chart-series-0')).strokeDasharray), 'none', 'the pattern is only for high contrast');
      await page.close();
    }

    // The "Data since" hint rides the answer, in the profile's zone, and stays hidden while there is no record.
    {
      const page = await mount(data);
      await page.waitForSelector('.insights-range-since');
      const hint = await page.$eval('.insights-range-since', node => node.textContent);
      assert.match(hint, /^Data since /, 'the range buttons carry the data-since hint');
      assert.ok(hint.length > 'Data since '.length, 'the hint names a date');
      await page.close();
      const quiet = JSON.parse(JSON.stringify(data));
      delete quiet.first_record;
      const empty = await mount(quiet);
      await empty.waitForFunction(() => document.querySelector('.insights-range .is-active'));
      assert.equal(await empty.$('.insights-range-since'), null, 'the hint stays hidden when the answer carries no first_record');
      await empty.close();
    }

    // The quota tables' times carry a date and a 24-hour clock in the profile zone (C12's Observed item): a weekly
    // peak read '10:33 PM' with no date, and a five-hour window can start on one day and end on the next, so a bare
    // clock time can even print the end before the start. All three cells go through the one absolute formatter.
    {
      const zoned = { ...data, quota: { ...data.quota,
        weekly_peak: [{ tool: 'claude', account: 'main', percent: 91.2, observed: '2026-12-01T22:33:00Z' }],
        windows: [
          { tool: 'claude', account: 'main', start: '2026-12-01T10:00:00Z', end: '2026-12-01T15:00:00Z', session_peak: 80, weekly_peak: 80, over_ninety_percent: false },
          // Unaligned boundary: 23:40Z is Dec 1 in UTC but already Dec 2 at 00:40 in Prague; the window ends the
          // next calendar day there, and the start must still sort before the end.
          { tool: 'claude', account: 'spare', start: '2026-12-01T23:40:00Z', end: '2026-12-02T00:40:00Z', session_peak: 60, weekly_peak: 60, over_ninety_percent: false },
        ] } };
      const page = await mount(zoned, { zone: 'Europe/Prague' });
      await page.waitForFunction(() => document.querySelector('#insights-quota table'));
      const cells = await page.evaluate(() => {
        const rows = table => [...table.tBodies[0].rows].map(row => [...row.cells].map(cell => cell.textContent));
        const weekly = [...document.querySelectorAll('#insights-quota table')].find(table => table.caption?.textContent === 'Weekly quota peaks');
        const windows = [...document.querySelectorAll('#insights-quota table')].find(table => !table.caption || table.caption.textContent !== 'Weekly quota peaks');
        return { weekly: rows(weekly), windows: rows(windows) };
      });
      const observed = cells.weekly[0][3];
      assert.match(observed, /Dec/, 'the Observed cell names the date');
      assert.match(observed, /2026/, 'the Observed cell names the year');
      assert.doesNotMatch(observed, /AM|PM/, 'the Observed cell is a 24-hour time');
      assert.match(observed, /23:33/, 'the Observed cell is the instant in the profile zone');
      const start = cells.windows[1][2], end = cells.windows[1][3];
      assert.match(start, /Dec 2/, 'a 23:40Z window starts on the profile zone\'s next calendar day');
      assert.match(end, /Dec 2/, 'its end is the following calendar day in the profile zone too');
      assert.ok(start.length > 5 && end.length > 5, 'the window bounds carry a date, not a bare clock time');
      assert.doesNotMatch(start + end, /AM|PM/, 'the window bounds are 24-hour times');
      await page.close();
    }

    assert.deepEqual(errors, [], `the page logged no errors: ${errors.join('; ')}`);
    console.log('test-usages-insights-page: ok');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
