// The gallery of the surface (ADR-0001 D50): fixed surfaces drawn by the production build in a headless browser, to be LOOKED AT by whoever
// changes their look. It goes the real way: the shell, a conversation reopened, the run's events, the lazy chunk, the validation, the official
// processor, the components; only the API is stubbed. It is a review tool: it asserts nothing about the pictures and CI does not run it.
// Usage: node apps/web/scripts/surface-gallery.mjs <out-dir> [--port N] [--only name,name] (CHROMIUM names a browser, else Playwright's cache)
import { build } from 'vite';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs';
import { homedir, tmpdir } from 'node:os';
import { extname, join, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));
const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT_CORE || 'playwright-core');
const argv = process.argv.slice(2);
const flag = (name) => (argv.includes(name) ? argv[argv.indexOf(name) + 1] : undefined);
const outArg = argv.find((a, i) => !a.startsWith('--') && !argv[i - 1]?.startsWith('--'));
if (!outArg) { console.error('usage: surface-gallery.mjs <out-dir> [--port N] [--only a,b]'); process.exit(2); }
const out = resolve(outArg);
const only = flag('--only')?.split(',');
mkdirSync(out, { recursive: true });

function executable() {
  if (process.env.CHROMIUM) return process.env.CHROMIUM;
  const cache = process.env.PLAYWRIGHT_BROWSERS_PATH || join(homedir(), '.cache', 'ms-playwright');
  if (!existsSync(cache)) return undefined;
  for (const d of readdirSync(cache).filter((n) => n.startsWith('chromium_headless_shell-')).sort().reverse()) {
    const p = join(cache, d, 'chrome-headless-shell-linux64', 'chrome-headless-shell');
    if (existsSync(p)) return p;
  }
  return undefined;
}

// ------------------------------------------------------------------------------------------------ the fixtures
const catalogId = JSON.parse(readFileSync(join(root, 'src/surface/vendor/catalog/catalog.json'), 'utf8')).catalogId;
const SID = 'eii_0123456789abcdef0123456789abcdef';
const node = (id, component, props = {}) => ({ id, component, ...props });
const bind = (path) => ({ '@path': path });
const column = (...leaves) => [node('root', 'Column', { children: leaves.map((l) => l.id) }), ...leaves];
const CITIES = ['上海', '宁波', '深圳', '青岛', '厦门', '天津'];
const PORTS = ['汉堡', '长滩', '鹿特丹', '洛杉矶', '新加坡', '迪拜'];
const shipments = (n) => Array.from({ length: n }, (_, i) => ({ id: `SH-2026-${String(i + 1).padStart(4, '0')}`, route: `${CITIES[i % 6]} → ${PORTS[(i * 5 + 1) % 6]}`,
  revenueCents: 12000000 + ((i * 7919) % 43) * 1730000, costCents: 9000000 + ((i * 3571) % 29) * 2410000 }));
const few = shipments(6);
const negative = [
  { id: 'SH-LOSS-1', route: '上海 → 汉堡', revenueCents: 1200000, costCents: 41500000 },
  { id: 'SH-ZERO', route: '宁波 → 长滩', revenueCents: 30000000, costCents: 30000000 },
  { id: 'SH-GAIN', route: '深圳 → 迪拜', revenueCents: 90000000, costCents: 40000000 },
  { id: 'SH-NEG', route: '青岛 → 新加坡', revenueCents: -5000000, costCents: 2000000 },
];
const data = { revenueCents: 115131613, costCents: 41500000, profitCents: 73631613, requiredRevenueCents: 53205128, gapCents: -1250000, marginPct: 63.95, targetPct: 22, shipments: few };
const money = [node('m1', 'MoneyMetric', { label: '总收入', value: bind('/revenueCents') }), node('m2', 'MoneyMetric', { label: '总成本', value: bind('/costCents') }),
  node('m3', 'MoneyMetric', { label: '总毛利', value: bind('/profitCents') })];
const margin = node('p', 'MarginMetric', { label: '毛利率', value: bind('/marginPct') });
const table = (id, label, filter = 'all') => node(id, 'ShipmentTable', { label, rows: bind('/shipments'), filter });
const grid = node('g', 'DataGrid', { label: '全部运单', rows: bind('/shipments'), filter: 'all' });
const detail = node('d', 'MasterDetail', { label: '运单明细', rows: bind('/shipments') });
const chart = node('c', 'RevenueChart', { label: '收入与成本', rows: bind('/shipments') });
const profit = node('mc', 'MetricChart', { label: '各运单毛利', rows: bind('/shipments'), metric: 'profit' });
const LONG = '这是一段很长的说明文字，用来检查换行和行宽：本季度华东出发的航线里，部分运单的燃油与港口附加费高于报价时的估计，导致毛利低于目标，需要在下一次报价时调整计价方式并复核长期合约。';
const LONG_ID = 'SH-2026-0001-REISSUED-AFTER-CUSTOMS-HOLD';

const surface = (nodes, value = data, extra = { currency: 'CNY', minorDigits: 2 }) => ({
  type: 'ACTIVITY_SNAPSHOT', messageId: SID, activityType: 'a2ui-surface', replace: true,
  content: { a2ui_operations: [
    { version: '1.0', createSurface: { surfaceId: SID, catalogId } },
    { version: '1.0', updateDataModel: { surfaceId: SID, path: '/', value } },
    { version: '1.0', updateComponents: { surfaceId: SID, components: nodes } },
  ], ...extra },
});
const pick = async (page) => { await page.locator('.surface tbody button').first().click(); };
const toggle = async (page) => { for (const b of await page.getByRole('button', { name: /^切换成表格/ }).all()) await b.click(); };

// a surface that can be refreshed (D53 to D57): what idp-host says beside it, and what the member does
const INPUT = { path: '/targetPct', kind: 'int', min: 0, max: 50 };
const bound = (...inputs) => ({ sources: [], ms: 5, inputs, refresh: true });
const setBefore = { ...bound(INPUT), sources: [{ source: 'shipment_profit', params: { target: 'member' }, rows: 6 }] };
const slider = node('s', 'MarginSlider', { label: '目标毛利率', value: bind('/targetPct') });
const form = node('f', 'DynamicForm', { label: '调整目标', value: bind('/targetPct') });
const preview = node('b', 'PreviewButton', { label: '预览目标', action: 'previewTarget' });
const board = surface(column(...money, margin, slider, form, preview, table('t', '运单明细')));
const set = (v) => async (page) => { await page.getByRole('slider').fill(String(v)); };
const press = (name, then) => async (page) => { await page.locator('.surface').getByRole('button', { name }).first().click(); await then(page); };
const alerted = (page) => page.locator('.surface [role="alert"]').waitFor();
const both = (...acts) => async (page) => { for (const a of acts) await a(page); };
const refused = (status, code) => ({ status, body: { error: { code, message: 'x' } } });

export const CASES = {
  // each component alone (the containers hold the least that shows them)
  'c-column': { s: surface([node('root', 'Column', { children: ['a', 'b'] }), node('a', 'Text', { text: '第一段' }), node('b', 'Text', { text: '第二段' })]) },
  'c-row': { s: surface([node('root', 'Row', { children: ['m1', 'm2'] }), money[0], money[1]]) },
  'c-card': { s: surface([node('root', 'Card', { title: '本季度概况', children: ['m1', 't', 'inner'] }), money[0], node('t', 'Text', { text: '卡片里的文字。' }),
    node('inner', 'Card', { title: '内层卡片', children: ['p'] }), margin]) },
  'c-text': { s: surface(column(node('a', 'Text', { text: LONG }))) },
  'c-moneymetric': { s: surface(column(money[0])) },
  'c-marginmetric': { s: surface(column(margin)) },
  'c-marginslider': { s: surface(column(node('a', 'MarginSlider', { label: '目标毛利率', value: bind('/targetPct') }))) },
  'c-dynamicform': { s: surface(column(node('a', 'DynamicForm', { label: '调整目标', value: bind('/targetPct') }))) },
  'c-previewbutton': { s: surface(column(node('a', 'PreviewButton', { label: '预览目标', action: 'previewTarget' }))) },
  'c-shipmenttable': { s: surface(column(table('a', '运单明细'))) },
  'c-datagrid': { s: surface(column(grid)), act: pick },
  'c-masterdetail': { s: surface(column(detail)) },
  'c-revenuechart': { s: surface(column(chart)) },
  'c-metricchart': { s: surface(column(profit)) },
  'c-approvalpreview': { s: surface(column(node('a', 'ApprovalPreview', { label: '复核清单', rows: bind('/shipments'), action: 'previewReview' }))) },
  // typical compositions
  'x-metrics-table': { s: surface(column(...money, table('t', '运单明细'))) },
  'x-dashboard': { s: surface(column(...money, margin, chart, grid, detail)), act: pick },
  'x-detail': { s: surface(column(grid, detail)), act: pick },
  'x-row-charts': { s: surface([node('root', 'Column', { children: ['r'] }), node('r', 'Row', { children: ['c', 'mc'] }), chart, profit]) },
  'x-chart-as-table': { s: surface(column(chart)), act: toggle },
  'x-interactive-only': { s: surface(column(node('a', 'MarginSlider', { label: '目标毛利率', value: bind('/targetPct') }), node('b', 'DynamicForm', { label: '调整目标', value: bind('/targetPct') }),
    node('c', 'PreviewButton', { label: '预览目标', action: 'previewTarget' }))) },
  'x-long-text': { s: surface([node('root', 'Column', { children: ['a', 'b', 'k', 'c', 'mc'] }), node('a', 'Text', { text: LONG }), node('b', 'MoneyMetric', { label: LONG, value: bind('/revenueCents') }), node('k', 'MoneyMetric', { label: '短标签', value: bind('/costCents') }),
    node('c', 'Card', { title: LONG, children: ['t'] }), table('t', LONG), { ...profit, label: LONG }],
    { ...data, revenueCents: 900719925474099, shipments: [{ id: LONG_ID, route: '上海洋山深水港区四期自动化码头 → 鹿特丹马斯夫拉克特二期', revenueCents: 900719925474099, costCents: 1 }] }) },
  'x-many-rows': { s: surface(column(grid, chart), { shipments: shipments(64) }) },
  'x-negative-zero': { s: surface(column(node('g0', 'MoneyMetric', { label: '缺口', value: bind('/gapCents') }), node('z', 'MoneyMetric', { label: '零值', value: bind('/costCents') }),
    node('p', 'MarginMetric', { label: '毛利率', value: bind('/marginPct') }), profit, chart, table('t', '亏损与持平')),
    { gapCents: -1250000, costCents: 0, marginPct: -8.4, shipments: negative }) },
  'x-many-metrics': { s: surface(column(...money, margin, node('g0', 'MoneyMetric', { label: '缺口', value: bind('/gapCents') }), node('t', 'Text', { text: '以上为本季度合计。' }),
    node('m4', 'MoneyMetric', { label: '要求收入', value: bind('/requiredRevenueCents') }), node('s', 'MarginSlider', { label: '目标毛利率', value: bind('/targetPct') }), node('p2', 'MarginMetric', { label: '毛利率', value: bind('/marginPct') }))) },
  'x-nested-cards': { s: surface([node('root', 'Column', { children: ['a', 'r'] }), node('a', 'Card', { title: '华东出发', children: ['m1', 'm2', 'n', 'b'] }), money[0], money[1], node('n', 'Text', { text: '两条航线的毛利低于目标。' }),
    node('b', 'Card', { title: '亏损运单', children: ['t'] }), table('t', '运单表'), node('r', 'Row', { children: ['c1', 'c2'] }), node('c1', 'Card', { title: '收入', children: ['c'] }), chart, node('c2', 'Card', { title: '毛利', children: ['mc'] }), profit]) },
  'x-empty': { s: surface(column(table('a', '亏损运单', 'loss'), chart), { shipments: [] }) },
  'x-no-currency': { s: surface(column(...money, chart, table('t', '运单明细')), data, {}) },
  // refreshing, and setting the target
  'r-inputs': { s: board, bound: bound(INPUT) },
  'r-pending': { s: board, bound: bound(INPUT), act: set(41) },
  'r-field-wrong': { s: board, bound: bound(INPUT), act: async (page) => { await page.getByRole('spinbutton').fill('77'); } },
  'r-narrow': { s: board, bound: bound({ ...INPUT, min: 15, max: 35 }), act: set(35) },
  'r-pinned': { s: board, bound: bound() },
  'r-none': { s: board },
  'r-focus': { s: board, bound: bound(INPUT), act: async (page) => { await page.getByRole('slider').focus(); await page.keyboard.press('ArrowRight'); } },
  'r-refreshing': { s: board, bound: bound(INPUT), refresh: null, act: press('刷新', (page) => page.locator('.surface [aria-busy="true"]').first().waitFor()) },
  'r-applying': { s: board, bound: bound(INPUT), refresh: null, act: both(set(41), press(/^应用/, (page) => page.locator('.sf-apply [aria-busy="true"]').waitFor())) },
  'r-failed': { s: board, bound: bound(INPUT), refresh: refused(502, 'surface.fetch_failed'), act: press('刷新', alerted) },
  'r-barred': { s: board, bound: bound(INPUT), refresh: refused(409, 'APP_REVOKED'), act: press('刷新', alerted) },
  'r-set': { s: surface(column(...money, margin, slider, form, preview), { ...data, targetPct: 41 }), bound: setBefore },
  'r-set-pending': { s: surface(column(...money, margin, slider, form, preview), { ...data, targetPct: 41 }), bound: setBefore, act: set(30) },
  'r-reverting': { s: surface(column(...money, slider, table('t', '运单明细')), { ...data, targetPct: 41 }), bound: setBefore, refresh: null, act: press(/^还原/, (page) => page.locator('.sf-apply [aria-busy="true"]').waitFor()) },
  'r-closed': { s: board, bound: bound(INPUT), refresh: refused(409, 'surface.refresh_unavailable'), act: press('刷新', alerted) },
  'r-often': { s: board, bound: bound(INPUT), refresh: refused(429, 'QUOTA_EXCEEDED'), act: press('刷新', alerted) },
  'r-refused': { s: board, bound: bound(INPUT), refresh: refused(422, 'surface.set_invalid'), act: both(set(41), press(/^应用/, alerted)) },
  'r-refreshed': { s: board, bound: bound(INPUT), refresh: { status: 200, body: { snapshot: surface(column(...money, margin, slider, form, preview, table('t', '运单明细')), { ...data, targetPct: 41, requiredRevenueCents: 70338983 }), bound: bound(INPUT), asOf: '2026-12-22T06:15:09Z' } },
    act: both(set(41), press(/^应用/, (page) => page.locator('.surface-asof', { hasText: '14:15:09' }).waitFor())) },
  'r-alone': { s: surface(column(slider)), bound: bound(INPUT) },
  'r-dashboard': { s: surface(column(...money, slider, chart, grid, detail)), bound: bound(INPUT), act: both(pick, set(30)) },
  // states
  'z-loading': { s: surface(column(money[0])), hold: 'chunk' },
  'z-restoring': { s: surface(column(money[0])), hold: 'events' },
  'z-failed': { s: surface(column(money[0]), { revenueCents: 'x' }) },
  'z-older': { s: surface(column(money[0])), older: true },
  'z-fetch-failed': { s: null, failed: true },
  'z-unavailable': { s: null, gone: true },
  'z-unloaded': { s: surface(column(money[0])), hold: 'abort' },
};

// ------------------------------------------------------------------------------------------------ the build and its server
const dist = mkdtempSync(join(tmpdir(), 'surface-gallery-'));
await build({ root, configFile: join(root, 'vite.config.ts'), logLevel: 'error', build: { outDir: dist, emptyOutDir: true } });
const TYPES = { '.js': 'text/javascript', '.css': 'text/css', '.html': 'text/html; charset=utf-8', '.svg': 'image/svg+xml', '.png': 'image/png' };
// the shell's policy, as internal/api/web.go sends it: a picture that only works without it would mislead
const CSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'";
const server = createServer((req, res) => {
  let file = resolve(dist, `.${new URL(req.url, 'http://x').pathname}`);
  if (!file.startsWith(dist + sep) || !existsSync(file) || !extname(file)) file = join(dist, 'index.html');
  res.writeHead(200, { 'Content-Type': TYPES[extname(file)] ?? 'application/octet-stream', 'Content-Security-Policy': CSP });
  res.end(readFileSync(file));
});
await new Promise((ok) => server.listen(Number(flag('--port') ?? 0), '127.0.0.1', ok));
const base = `http://127.0.0.1:${server.address().port}`;

// ------------------------------------------------------------------------------------------------ the API
const AT = '2026-12-22T03:47:14Z';
async function stub(page, c) {
  await page.route(/\/(v1|api)\/|shell-config\.json/, async (route) => {
    const path = new URL(route.request().url()).pathname;
    const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    if (path === '/shell-config.json') return json({ devMode: true, version: 'gallery' });
    if (path === '/v1/me') return json({ subject: 'dave', roles: [], memory: false, knowledge: false, connections: false });
    if (path === '/v1/workspaces') return json({ workspaces: [{ workspaceId: 'w1', name: 'ops', displayName: '运营' }] });
    if (path === '/v1/workspaces/ops') return json({ workspace: { workspaceId: 'w1', name: 'ops', displayName: '运营' }, roles: [], member: true });
    if (path.endsWith('/apps')) return json({ apps: [{ installation: { installationId: 'x', app: 'profit', version: '1.0.0' }, digest: 'd', manifest: { name: 'profit', version: '1.0.0', title: '利润看板', publisher: 'p', capabilities: [], actions: [
      { name: 'ask', title: '提问', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }] });
    if (path.endsWith('/inbox/stream')) return route.fulfill({ status: 200, contentType: 'text/event-stream', body: '' });
    if (path.endsWith('/inbox')) return json({ items: [] });
    if (path.endsWith('/conversations')) return json({ conversations: [{ threadId: 'thr_1', app: 'profit', action: 'ask', agent: 'a', runs: 1, firstAt: AT, lastAt: AT, lastRunId: 'ws_1' }] });
    // a conversation of four surfaces reads the last three again by itself: the first turn then holds the button (D47)
    const runs = c.older ? ['ws_1', 'ws_2', 'ws_3', 'ws_4'] : ['ws_1'];
    if (path.endsWith('/threads/thr_1/messages')) return json({ messages: [{ id: 'u1', role: 'user', content: '这个季度的利润情况怎么样？' },
      ...(c.failed ? [] : runs.flatMap((r, i) => [...(i ? [{ id: `u${r}`, role: 'user', content: '再看一次' }] : []), { id: `act_${r}`, role: 'assistant', kind: 'activity', activityType: 'a2ui-surface', content: '{}' }]))] });
    if (path.endsWith('/threads/thr_1/runs')) return json({ runs: runs.map((runId, i) => ({ runId, threadId: 'thr_1', status: c.failed ? 'FAILED' : 'COMPLETED', createdAt: AT.replace('47', String(47 + i)), finishedAt: AT, ...(c.failed ? { failureCode: 'surface.fetch_failed', failureMessage: 'x' } : {}) })) });
    if (/\/runs\/ws_\d\/events$/.test(path)) {
      if (c.hold === 'events') return; // never answered
      if (c.gone) return json({ error: { code: 'NOT_FOUND', message: 'gone' } }, 404);
      const events = [{ type: 'RUN_STARTED' }, c.s, ...(c.bound ? [{ type: 'CUSTOM', name: 'idp.host/surface.bound', value: c.bound }] : []), { type: 'RUN_FINISHED', outcome: { type: 'success' }, timestamp: Date.parse(AT) }];
      return route.fulfill({ status: 200, contentType: 'text/event-stream', body: events.map((e, i) => `id: ${i + 1}\ndata: ${JSON.stringify(e)}\n\n`).join('') });
    }
    if (path.endsWith('/surface')) return route.fulfill({ status: 204 }); // never refreshed
    if (path.endsWith('/surface/refresh')) return c.refresh ? json(c.refresh.body, c.refresh.status) : undefined; // null: never answered
    if (path.endsWith('/files')) return json({ files: [] });
    return json({ error: { code: 'NOT_FOUND', message: path } }, 404);
  });
  if (c.hold === 'chunk') await page.route(/\/assets\/SurfaceView-[\w-]+\.js$/, () => {});
  if (c.hold === 'abort') await page.route(/\/assets\/SurfaceView-[\w-]+\.js$/, (r) => r.abort());
}

const browser = await chromium.launch({ executablePath: executable(), args: ['--no-sandbox', '--host-resolver-rules=MAP * ~NOTFOUND , EXCLUDE 127.0.0.1'] });
const problems = [];
let shots = 0;
try {
  for (const [name, c] of Object.entries(CASES)) {
    if (only && !only.includes(name)) continue;
    for (const theme of ['light', 'dark']) {
      for (const width of [1280, 390]) {
        const context = await browser.newContext({ viewport: { width, height: 900 }, locale: 'zh-CN', timezoneId: 'Asia/Shanghai', reducedMotion: 'reduce' });
        const page = await context.newPage();
        page.on('console', (m) => { if (m.type() === 'error' && !c.hold && !c.gone && !/\/surface\/refresh$/.test(m.location().url)) problems.push(`${name} ${theme} ${width}: ${m.text()}`); });
        await page.addInitScript((t) => { sessionStorage.setItem('idp-workspace.token', 'gallery'); localStorage.setItem('idp-workspace.theme', t); }, theme);
        await stub(page, c);
        await page.goto(base);
        await page.getByRole('button', { name: '对话', exact: true }).click();
        if (width < 900) await page.locator('.side-toggle').first().click();
        await page.locator('.chat-item').first().click();
        await page.locator('.turn.assistant').first().waitFor();
        if (!c.failed) {
          const status = page.locator('.surface [role="status"]').last();
          if (c.hold === 'chunk' || c.hold === 'events') await page.waitForTimeout(500);
          else await status.filter({ hasText: /\S/ }).waitFor({ state: 'attached', timeout: 15000 });
        }
        if (/^[cxr]-/.test(name) && (await page.locator('.surface [role="status"]').textContent()) !== '界面已显示') problems.push(`${name} ${theme} ${width}: the surface is not shown: the fixture is wrong, or the code`);
        await c.act?.(page);
        // the conversation scrolls inside itself: give the window the height of what is in it, so that one picture holds it all
        const need = await page.evaluate(() => { const l = document.querySelector('.turn.assistant').parentElement; return innerHeight + l.scrollHeight - l.clientHeight; });
        if (need > 900) await page.setViewportSize({ width, height: Math.min(need + 40, 9000) });
        await page.mouse.move(0, 0);
        await page.waitForTimeout(150);
        const overflow = await page.evaluate(() => {
          const s = document.querySelector('.surface');
          if (!s) return [];
          const right = s.getBoundingClientRect().right;
          return [...s.querySelectorAll('*')].filter((e) => !e.closest('.sf-scroll, .sf-table') && e.getBoundingClientRect().width > 1 && e.getBoundingClientRect().right > right + 0.5).map((e) => e.getAttribute('class') ?? e.tagName).slice(0, 3);
        });
        if (overflow.length) problems.push(`${name} ${theme} ${width}: sticks out of the block: ${overflow.join(', ')}`);
        await page.locator('.turn.assistant').first().screenshot({ path: join(out, `${name}-${theme}-${width}.png`) });
        shots++;
        await context.close();
      }
    }
  }
} finally {
  await browser.close();
  server.closeAllConnections();
  server.close();
  rmSync(dist, { recursive: true, force: true });
}
for (const p of problems) console.log(p);
console.log(`${shots} pictures in ${out}`);
