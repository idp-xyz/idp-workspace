// The gallery of the shell and its pages (ADR-0001 D66): every page outside the conversation's text, drawn by the production build in a headless
// browser, to be LOOKED AT by whoever changes a base component. It goes the real way, as conversation-gallery.mjs does; only the API is stubbed. It is
// a review tool: it asserts nothing about the pictures and CI does not run it. It does say when a page scrolls sideways and what the console complained of.
// Usage: node apps/web/scripts/shell-gallery.mjs <out-dir> [--port N] [--only name,name] [--widths 1440,390] [--themes light,dark]
//   CHROMIUM names a browser, else Playwright's cache. The fonts are this machine's: FONTCONFIG_FILE may name a configuration with a member's fonts.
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
if (!outArg) { console.error('usage: shell-gallery.mjs <out-dir> [--port N] [--only a,b] [--widths 1440,390] [--themes light,dark]'); process.exit(2); }
const out = resolve(outArg);
const only = flag('--only')?.split(',');
const widths = (flag('--widths') ?? '1440,390').split(',').map(Number);
const themes = (flag('--themes') ?? 'light,dark').split(',');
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

// ------------------------------------------------------------------------------------------------ the fixtures (the page's clock stands at NOW)
const NOW = '2026-12-22T03:47:14Z';
const ago = (minutes) => new Date(Date.parse(NOW) - minutes * 60_000).toISOString();
const say = { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false };
const app = (name, title, actions, extra = {}) => ({ installation: { installationId: `i-${name}`, app: name, version: '1.2.0' }, digest: 'd', manifest: { name, version: '1.2.0', title, publisher: 'IDP', capabilities: [], actions, ...extra } });
const APPS = [
  app('margin', '利润看板', [{ name: 'analyse', title: '看利润', description: '按航线、客户或月份分析毛利，结果带一张可以调整目标的界面。', target: { kind: 'host.run', agent: 'margin-analyst' }, schedulable: true,
    input: { type: 'object', required: ['message', 'period'], properties: { message: { type: 'string', title: '想了解什么', description: '一句话说清楚范围，例如“十月以后亏损的航线”。' }, period: { type: 'string', title: '统计区间', enum: ['本月', '本季度', '本年'] }, target: { type: 'integer', title: '目标毛利率（%）' }, drafts: { type: 'boolean', title: '包含草稿运单', description: '草稿运单的成本还会变。' } }, additionalProperties: false } }]),
  app('handbook', '知识库助手', [{ name: 'ask', title: '问知识库助手', target: { kind: 'host.run', agent: 'kb-assistant' }, schedulable: true, input: say }]),
  app('contracts', '合同审阅', [{ name: 'review', title: '审阅合同', description: '对照公司的合同制度逐条检查，指出要改的地方。', target: { kind: 'host.run', agent: 'contract-reviewer' },
    input: { type: 'object', required: ['message', 'files'], properties: { message: { type: 'string' }, files: { type: 'array', items: { type: 'string', format: 'idp-file' }, description: '要审阅的文件' }, quote: { type: 'string', format: 'idp-file', title: '对照的报价单' }, customerId: { type: 'string' } }, additionalProperties: false } }]),
  app('customs', '跨境清关与合规文件助手', [{ name: 'check', title: '检查一票货物的清关文件是否齐全并列出缺少的单证', target: { kind: 'host.run', agent: 'customs' }, input: say }]),
  app('refunds', '退款', [{ name: 'approve', title: '同意', target: { kind: 'eer.decision', decision: 'approve' }, input: { type: 'object' } }, { name: 'reject', title: '拒绝', target: { kind: 'eer.decision', decision: 'reject' }, input: { type: 'object' } }]),
];
const source = (n, title) => ({ n, title, url: `https://source-${n}.example/articles/2026/customs`, fetchedAt: ago(200), cited: true });
let serial = 0;
const item = (kind, title, minutes, extra = {}) => ({ itemId: `it-${++serial}`, workspaceId: 'w1', producer: 'p', externalRef: `e${serial}`, kind, title, ref: { system: 'orders', kind: 'order', id: `${serial}` }, priority: 'normal', actions: [], entities: [], status: 'open', version: 1, createdAt: ago(minutes), updatedAt: ago(minutes), ...extra });
// an item of the run follower: titles and summaries in its own forms (internal/runs/testdata/run_items.json)
const run = (title, minutes, extra = {}) => item('run', title, minutes, { producer: 'idp-workspace', ref: { system: 'host', kind: 'run', id: `ws_${serial + 1}` }, ...extra });
const DECIDE = [{ app: 'refunds', action: 'approve', label: '同意' }, { app: 'refunds', action: 'reject', label: '拒绝' }];
const ITEMS = [
  // what the service says about scheduled tasks (internal/workspace/schedules.go)
  item('notification', '每天早上的制度变更 · 12月21日 08:00 — not run', 1667, { producer: 'idp-workspace', ref: { system: 'app:handbook', kind: 'schedule', id: '6071a2b3-0000-4000-8000-000000000001' }, summary: 'It did not run: the service was not available at that time.' }),
  item('notification', '承运人费率 · 12月21日 09:00 — paused', 1607, { producer: 'idp-workspace', ref: { system: 'app:handbook', kind: 'schedule', id: '6071a2b3-0000-4000-8000-000000000004' }, summary: 'The schedule is paused: it failed three times in a row.' }),
  item('notification', 'The consent for scheduled tasks ends soon', 600, { producer: 'idp-workspace', ref: { system: 'external', kind: 'schedule-grant', id: 'g1' }, summary: 'Your consent to run tasks while you are away ends on 2026-12-28. Give it again to keep them running.' }),
  run('每天早上的制度变更 · 12月18日 08:00 — finished', 5747, { readAt: ago(4300), status: 'resolved', resolution: { outcome: 'superseded', by: 'idp-workspace', at: ago(1667) }, summary: '昨天没有新增制度。' }),
  item('approval', '退款 4,200.00 元：订单 1001，客户称货物在宁波港受潮', 3, { priority: 'urgent', summary: '客户提供了三张照片。**保险已报案**，承运人尚未回复。', actions: DECIDE, entities: [{ type: 'order', id: '1001' }, { type: 'customer', id: 'C1001' }], dueAt: '2026-12-22T10:00:00Z', ref: { system: 'eer', kind: 'execution', id: '1' } }),
  run('修改收货地址 — awaiting confirmation', 8, { priority: 'high', dueAt: '2026-12-22T04:02:14Z', summary: "The agent wants to call orders__change_address and waits for the run owner's confirmation in the conversation. The request expires at 2026-12-22 04:02:14 UTC; an expired request counts as rejected." }),
  run('看利润 — finished', 12, { summary: '生成了一个界面' }),
  run('每周航线周报 — finished', 47, { readAt: ago(40), sources: [source(1, '清关时间统计 2026'), source(2, '港口拥堵公告')], knowledgeSources: [{ n: 3, title: '人工确认制度', documentId: 'doc-1', where: '第 2 节', source: 'policies', cited: true }],
    summary: '三条航线里 **宁波 → 长滩** 毛利最低，只有 18.0% [1]。\n\n- 滞期费由我方承担，占成本的 7%\n- 建议下一次报价把滞期费单独列出 [3]' }),
  run('核对十一月账单 — failed', 95, { summary: 'MODEL_ERROR the provider did not answer within 120 s' }),
  run('看利润 — failed', 96, { summary: 'surface.fetch_failed the data for this view could not be loaded' }),
  run('审阅合同 — failed', 97, { readAt: ago(90), summary: 'Files delivered: 审阅意见, 初稿.docx\n\nRUN_TIMEOUT the run exceeded its time limit' }),
  run('整理承运人报价 — running', 1, { readAt: ago(1), summary: 'The agent run ws_7 has started.' }),
  run('登记新承运人 — waiting for input', 20, { readAt: ago(15), summary: 'The run ws_8 waits for input that cannot be given in the Workspace.' }),
  run('清理旧标签 — finished', 130, { readAt: ago(120), summary: 'The run finished without a text answer.' }),
  // written before the conversation could take the decision
  run('取消订单 1002 — awaiting confirmation', 5000, { readAt: ago(4900), summary: "The agent wants to call orders__cancel, orders__refund and waits for the run owner's confirmation. It cannot be confirmed in the Workspace yet." }),
  item('task', '补充客户 C1002 的开票信息', 180, { priority: 'low', readAt: ago(100), entities: [{ type: 'customer', id: 'C1002' }] }),
  item('notification', '承运人更新了十二月的燃油附加费', 300, { summary: '新的费率从 2026-12-25 起生效，适用于全部远洋航线。', readAt: ago(290), ref: { system: 'carrier-notices', kind: 'n', id: '1' } }),
  run('生成地址变更单 — finished', 1500, { summary: 'Files delivered: 地址变更单.docx, 地址核对表.xlsx\n\n变更单已经写好，**新地址**以核对表为准。', readAt: ago(1400) }),
  item('approval', '折扣申请：客户 C1003 要求 12%', 2900, { status: 'resolved', resolution: { outcome: '同意', by: 'dave', at: ago(2000) }, readAt: ago(2100), ref: { system: 'eer', kind: 'execution', id: '2' } }),
  item('approval', '重复的付款申请 PO-2026-0417', 4300, { status: 'withdrawn', readAt: ago(4000) }),
  run('汇总十月异常 — result unavailable', 9000, { readAt: ago(8000), summary: 'The workspace could not follow run ws_9.' }),
  item('notification', '系统维护完成', 20000, { archivedAt: ago(10000), readAt: ago(15000) }),
];
const report = (n, title, text, extra = {}) => ({ reportId: `r${n}`, documentId: `doc-${n}`, uri: `kb://policies/${title}.md`, title, text, reportedBy: 'erin', reportedAt: ago(n * 170), status: 'open', ...extra });
const REPORTS = [report(1, '人工确认制度', '第 2 节写的是三天，九月已经改成五天了。', { where: '第 2 节 > 时限' }), report(2, '差旅报销标准（2026 年修订版，含境外差旅与临时出差的特别规定）', '表格里一线城市的住宿上限和财务公告不一致。')];

const QUESTIONS = ['目标毛利率定多少合适？给我一个可以调的界面', '订单 1001 到哪里了？', '请整理一份智能体的技术与产品版图，附上来源，并按成熟度给每一类打分', '清关要多久？', '把订单 1001 的地址改成宁波', '这三条航线的毛利为什么不一样？', '承运人合约里的滞期费条款怎么写更稳妥，给三个版本', '列出十一月的异常运单', '帮我写一封催款邮件', '长滩港口现在拥堵吗', 'SH-2026-0001-REISSUED-AFTER-CUSTOMS-HOLD-AND-TRANSSHIPMENT 的状态', '新员工接入流程', '合同到期前多久提醒', '上海到汉堡的平均时效', '周报模板'];
const TALKS = QUESTIONS.map((title, i) => ({ threadId: `thr_${i}`, title, app: ['margin', 'handbook', 'contracts'][i % 3], action: ['analyse', 'ask', 'review'][i % 3], agent: ['margin-analyst', 'kb-assistant', 'contract-reviewer'][i % 3], runs: 1, firstAt: ago(i * i * 90 + 13), lastAt: ago(i * i * 90 + 13), lastRunId: `ws_${i}` }));

const doc = (n, title, status, extra = {}) => ({ documentId: `doc-${n}`, title, uri: `kb://policies/${['制度', '合同', '报价', '交接'][n % 4]}/${title}`, status, version: 1, docType: ['制度', '合同', '报价', ''][n % 4], owner: ['dave', 'erin', ''][n % 3], validFrom: '2026-09-01', reviewDue: n % 2 ? '2027-03-01' : undefined, ingest: { state: 'succeeded' }, original: { mediaType: 'application/pdf', byteSize: 1, sha256: 'x' }, ...extra });
const DOCS = [
  doc(1, '人工确认制度.md', 'active', { version: 3 }), doc(2, '差旅报销标准（2026 年修订版，含境外差旅与临时出差的特别规定）.docx', 'active', { version: 12 }), doc(3, '承运人合约模板.pdf', 'pending', { ingest: { state: 'running' } }),
  doc(4, '港口附加费.xlsx', 'pending', { ingest: { state: 'queued' } }), doc(5, '扫描件-2019-报关单.pdf', 'active', { ingest: { state: 'failed', error: 'no_text' } }), doc(6, '旧版接入流程.md', 'superseded'), doc(7, '试行办法.md', 'expired', { ingest: { state: 'truncated' } }),
  doc(8, '已停用的费率表.xlsx', 'revoked'), doc(9, '人工确认制度-副本.md', 'duplicate', { ingest: undefined, duplicateOf: { documentId: 'doc-1' } }), doc(10, '丢失的别名.md', 'orphaned', { ingest: undefined, duplicateOf: { reason: 'withdrawn' } }),
];
const OUTLINE = ['第 1 节 适用范围', '第 2 节 时限', '第 2 节 > 特殊情况', '第 3 节 责任人与代理人的指定、变更和交接', '附录 A'].map((label, i) => ({ label, chunkCount: i + 1, locator: { headings: [label] } }));
const PASSAGES = ['付款、删除、对外发送等不可撤销的操作，执行前必须由负责人确认。\n确认的时限是五个工作日；超过时限没有确认的，操作自动取消，并通知发起人。', '负责人不在时，由其在系统里指定的代理人确认。代理人不能再转交。'];
const BASES = [{ name: 'policies', displayName: '制度与流程', scope: 'department', status: 'active', canWrite: true, canManage: true }, { name: 'contracts', displayName: '合同库', scope: 'department', status: 'active', canWrite: false, canManage: true }];
const MEMORY = ['负责华东区的运单，关注宁波与上海两个港口。', '报价时习惯先看毛利率，再看时效；低于 20% 的航线要单独说明原因。', `正在准备明年的承运人合约谈判。${'三条主要航线的附加费口径要先统一，燃油附加费按月调整，港口拥堵附加费按实际发生结算；'.repeat(8)}`, '邮件用简体中文，金额写人民币。'].map((content, i) => ({ id: `m${i}`, content, createdAt: ago(1440 * (i + 1)), validUntil: '2027-03-22T00:00:00Z', ref: `ws_${i + 40}`, tags: [] }));
const CONNECTIONS = [
  { id: 'github', title: 'GitHub', status: 'connected', scope: 'repo read:org', reviewer: { status: 'not_connected' } }, { id: 'notion', title: 'Notion', status: 'not_connected' },
  { id: 'jira', title: 'Jira（客户服务项目）', status: 'reauthorization_required', reason: 'insufficient_scope' }, { id: 'rates', title: '承运人费率', status: 'not_required' },
];
const MEMBERS = [['alice', ['owner', 'approver']], ['bob', []], ['dave', ['approver']], ['erin.zhang@long-department-name.example.com', ['finance', 'approver', 'auditor']]].map(([subject, roles]) => ({ subject, roles, addedBy: 'alice', addedAt: ago(9999) }));
const RELEASES = [...APPS.map((a) => ({ name: a.manifest.name, version: '1.2.0', digest: 'd', status: 'published', manifest: a.manifest, publishedBy: 'alice', publishedAt: ago(5000) })),
  { name: 'margin', version: '1.1.0', digest: 'd', status: 'revoked', manifest: APPS[0].manifest, publishedBy: 'alice', publishedAt: ago(9000), revocation: { by: 'alice', at: ago(5000), reason: '毛利的口径有误，已由 1.2.0 取代' } }];
const INSTALLED = [['margin', 'published'], ['handbook', 'published'], ['quotes', 'revoked']].map(([name, releaseStatus], i) => ({ installationId: `n${i}`, app: name, version: '1.2.0', config: {}, revision: i + 1, releaseStatus }));
const AUDIT = ['member.put', 'app.install', 'app.publish', 'member.delete', 'app.revoke', 'workspace.create', 'app.uninstall', 'member.put'].map((action, i) => ({ id: i, at: ago(i * 400 + 20), subject: i % 3 ? 'alice' : 'dave', action, resourceId: ['us-ops/erin', 'us-ops/margin', 'margin@1.2.0', 'us-ops/frank', 'margin@1.1.0', 'us-ops', 'us-ops/quotes', 'us-ops/a-member-with-a-rather-long-subject@long-department-name.example.com'][i], detail: null }));

// the scheduled tasks (D133): one of every state, and what an administrator reads of them
const sid = (n) => `6071a2b3-0000-4000-8000-${String(n).padStart(12, '0')}`;
const fired = (n, dueAt, extra = {}) => ({ firingId: sid(900 + n), scheduleId: sid(1), dueAt, origin: 'time', status: 'done', runId: `ws_${n}`, threadId: `thr_${n}`, startedAt: dueAt, endedAt: dueAt, ...extra });
const task = (n, name, days, at, extra = {}) => ({ scheduleId: sid(n), workspaceId: 'w1', app: 'handbook', action: 'ask', name, input: { message: '昨天新增了哪些制度？列出名字和负责人。' }, rule: { days, at, tz: 'Asia/Shanghai' }, status: 'active', nextDue: '2026-12-23T00:00:00Z', failures: 0, version: 1, createdAt: ago(9999), updatedAt: ago(9999), ...extra });
const TASKS = [
  task(1, '每天早上的制度变更', [1, 2, 3, 4, 5], ['08:00'], { last: fired(1, '2026-12-22T00:00:00Z') }),
  task(2, '看利润', [1, 3, 5], ['08:00', '18:00'], { app: 'margin', action: 'analyse', input: { message: '本月亏损的航线', period: '本月' }, last: fired(2, ago(1), { origin: 'manual', status: 'running' }) }),
  task(3, '每月最后一天的航线毛利汇总，发给柏林的同事开会前看（含燃油附加费和港口拥堵附加费的明细）', undefined, ['09:00'], { rule: { monthDay: 'last', at: ['09:00'], tz: 'Europe/Berlin' }, nextDue: '2026-12-31T08:00:00Z', last: fired(3, '2026-11-30T08:00:00Z', { status: 'skipped', code: 'missed', threadId: undefined }) }),
  task(4, '承运人费率', [1], ['09:00'], { status: 'paused', pausedCode: 'failures', nextDue: undefined, failures: 3, last: fired(4, '2026-12-21T01:00:00Z', { status: 'failed', code: 'run_failed' }) }),
  task(5, '合同到期提醒', [1, 2, 3, 4, 5, 6, 7], ['07:30'], { app: 'margin', action: 'analyse', status: 'paused', pausedCode: 'invalid_input', nextDue: undefined }),
  task(6, '放假前停用的周报', [5], ['17:00'], { status: 'paused', nextDue: undefined, last: fired(6, '2026-12-18T09:00:00Z') }),
];
const FIRED = [fired(1, '2026-12-22T00:00:00Z'), fired(11, ago(900), { origin: 'manual', code: 'cancelled' }), fired(12, '2026-12-21T00:00:00Z', { status: 'failed', code: 'run_failed' }), fired(13, '2026-12-18T00:00:00Z', { status: 'skipped', code: 'still_running', threadId: undefined }), ...Array.from({ length: 16 }, (_, i) => fired(20 + i, new Date(Date.parse('2026-12-17T00:00:00Z') - i * 86_400_000).toISOString()))];
const OVERVIEW = {
  members: [['alice', 'active', false, 3, 4], ['bob', 'none', false, 0, 0], ['dave', 'active', true, 1, 0], ['erin.zhang@long-department-name.example.com', 'refused', false, 0, 2], ['frank', 'revoking', false, 0, 0]].map(([subject, grant, held, active, started]) => ({ subject, grant, held, active, started })),
  schedules: TASKS.map((t, i) => ({ scheduleId: t.scheduleId, workspaceId: i % 2 ? 'w2' : 'w1', subject: ['alice', 'dave', 'erin.zhang@long-department-name.example.com'][i % 3], app: t.app, action: t.action, status: t.status, pausedCode: t.pausedCode, nextDue: t.nextDue, lastDue: t.last?.dueAt, lastStatus: t.last?.status, failures: t.failures, started: i, createdAt: t.createdAt })),
};
const CONSENT = { state: 'active', grantedAt: ago(9999), expiresAt: '2027-03-15T02:00:00Z', held: false };
const waiting = (code) => TASKS.slice(0, 2).map((t) => ({ ...t, status: 'paused', pausedCode: code, nextDue: undefined }));
const newTask = async (page) => { await page.getByRole('button', { name: '新建任务' }).click(); await page.getByLabel('助手的动作').selectOption('margin/analyse'); };

const tab = (page, name) => page.getByRole('tab', { name }).click();
/** nav: the page to go to (none: the inbox); full: everything is there; act: what the member does before the picture */
export const CASES = {
  inbox: { full: true },
  'inbox-empty': {},
  'inbox-all': { full: true, act: (page) => tab(page, /^全部/) },
  'inbox-archived': { full: true, act: (page) => tab(page, /^已归档/) },
  'inbox-filtered': { full: true, act: async (page) => { await page.getByRole('combobox', { name: '种类' }).selectOption('approval'); await page.getByRole('searchbox', { name: '搜索' }).fill('没有这样的事项'); } },
  conversation: { full: true, nav: '对话', chat: true, act: async (page, narrow) => { await page.locator('.chat-item', { hasText: '周报模板' }).waitFor({ state: 'attached' }); if (narrow) await page.getByRole('button', { name: '显示对话列表' }).click(); await page.locator('.chat-item', { hasText: '把订单 1001 的地址' }).click(); await page.locator('.turn.assistant').waitFor(); if (narrow) await page.getByRole('button', { name: '显示对话列表' }).click(); } },
  'conversation-empty': { nav: '对话', chat: true, act: (page, narrow) => (narrow ? page.getByRole('button', { name: '显示对话列表' }).click() : undefined) },
  'conversation-new': { full: true, nav: '对话', chat: true },
  launcher: { full: true, nav: '发起' },
  'launcher-files': { full: true, nav: '发起', act: async (page) => {
    const files = (...names) => names.map((name, i) => ({ name, mimeType: 'application/pdf', buffer: Buffer.alloc(3000 * (i + 1) ** 5, 'x') }));
    const form = page.getByRole('form', { name: /审阅合同/ });
    await form.getByRole('group', { name: 'files' }).getByLabel('选择文件', { exact: true }).first().setInputFiles(files('承运合同（2027 年续签稿，含附加费与滞期费条款的修改说明）.pdf', '附件一, 费率.xlsx', '超出配额.pdf'));
    await form.getByRole('alert').waitFor();
    await form.getByRole('group', { name: '对照的报价单' }).getByLabel('选择文件', { exact: true }).first().setInputFiles(files('报价单.pdf'));
    await form.getByText('报价单.pdf').waitFor();
  } },
  'my-knowledge': { full: true, nav: '我的知识库' },
  'my-knowledge-empty': { nav: '我的知识库' },
  'knowledge-admin': { full: true, nav: '知识库管理' },
  'knowledge-admin-empty': { nav: '知识库管理' },
  'knowledge-upload': { full: true, nav: '我的知识库', act: async (page) => {
    await page.getByLabel('选择文件', { exact: true }).setInputFiles([['接入流程.md', 'text/markdown'], ['重复的制度.md', 'text/markdown'], ['照片.heic', 'image/heic'], ['太旧的格式.md', 'text/markdown']].map(([name, mimeType]) => ({ name, mimeType, buffer: Buffer.from('# 标题\n\n正文') })));
    await page.getByRole('list', { name: '上传结果' }).getByText('已入库').waitFor();
    await page.getByLabel('业务对象').fill('没有冒号');
    await page.getByLabel('选择文件', { exact: true }).setInputFiles([{ name: 'x.md', mimeType: 'text/markdown', buffer: Buffer.from('x') }]);
    await page.getByRole('alert').waitFor();
  } },
  'knowledge-document': { full: true, nav: '知识库管理', act: async (page) => { await page.getByRole('button', { name: '人工确认制度.md' }).click(); await page.getByRole('button', { name: /^第 2 节 时限/ }).click(); await page.locator('.kb-text').first().waitFor(); } },
  'knowledge-document-report': { full: true, nav: '知识库管理', act: async (page) => { await page.getByRole('button', { name: '人工确认制度.md' }).click(); await page.getByRole('button', { name: '报错', exact: true }).click(); await page.getByRole('button', { name: '提交报错' }).click(); } },
  memory: { full: true, nav: '记忆' },
  'memory-empty': { nav: '记忆' },
  connections: { full: true, nav: '已连接的服务' },
  'connections-empty': { nav: '已连接的服务' },
  'connections-focus': { full: true, path: '/connections/jira' },
  'connections-error': { full: true, nav: '已连接的服务', refuse: /\/v1\/me\/connections$/ },
  'connection-failed': { full: true, path: '/oauth/callback?error=access_denied&state=s' },
  schedules: { full: true, nav: '定时任务' },
  'schedules-empty': { nav: '定时任务', grant: { state: 'none', held: false } },
  'schedules-waiting': { full: true, nav: '定时任务', grant: { state: 'refused', held: false }, tasks: waiting('grant_refused') },
  'schedules-revoking': { full: true, nav: '定时任务', grant: { state: 'revoking', held: false }, tasks: waiting('no_grant') },
  'schedules-held': { full: true, nav: '定时任务', grant: { ...CONSENT, expiresAt: '2026-12-26T02:00:00Z', held: true }, tasks: TASKS.slice(0, 2) },
  'schedules-history': { full: true, path: `/schedules/${sid(4)}`, act: async (page) => { await page.getByRole('button', { name: '运行记录' }).first().click(); await page.getByText('没有运行').first().waitFor(); } },
  'schedules-form': { full: true, nav: '定时任务', act: newTask },
  'schedules-form-month': { full: true, nav: '定时任务', grant: { state: 'none', held: false }, act: async (page) => {
    await newTask(page);
    await page.getByRole('radio', { name: '每月' }).check();
    await page.getByRole('button', { name: '添加时刻' }).click();
    await page.getByRole('button', { name: '更改时区' }).click();
    await page.getByLabel('时区').selectOption('Europe/Berlin');
  } },
  'schedules-form-wrong': { full: true, nav: '定时任务', act: async (page) => {
    await newTask(page);
    for (const d of ['周一', '周二', '周三', '周四', '周五']) await page.getByRole('button', { name: d }).click();
    await page.getByRole('button', { name: '添加时刻' }).click();
    await page.getByLabel('第 2 个时刻', { exact: true }).fill('08:30');
    await page.getByRole('button', { name: '保存' }).click();
  } },
  'schedules-edit': { full: true, nav: '定时任务', act: (page) => page.getByRole('button', { name: '编辑' }).nth(4).click() },
  'schedules-error': { full: true, nav: '定时任务', refuse: /\/us-ops\/schedules$/ },
  'consent-done': { full: true, path: '/schedules/callback?code=c&state=s' },
  'consent-refused': { full: true, path: '/schedules/callback?error=access_denied&state=s', grant: { state: 'none', held: false } },
  'admin-members': { full: true, nav: '管理' },
  'admin-apps': { full: true, nav: '管理', act: (page) => tab(page, '应用') },
  'admin-schedules': { full: true, nav: '管理', act: async (page) => { await tab(page, '定时任务'); await page.getByRole('heading', { name: '所有定时任务' }).waitFor(); } },
  'admin-audit': { full: true, nav: '管理', act: (page) => tab(page, '审计') },
  toasts: { full: true, act: async (page) => { await page.getByRole('button', { name: '同意' }).first().click(); await page.locator('.toast').waitFor(); await page.getByRole('button', { name: '拒绝' }).first().click(); await page.locator('.toast.error').waitFor(); } },
  // where the keyboard is: on the dark bar, in the navigation, on a button, in a field
  'focus-bar': { full: true, act: async (page) => { await page.getByRole('button', { name: '退出' }).focus(); await page.keyboard.press('Shift+Tab'); } },
  'focus-nav': { full: true, act: async (page) => { await page.getByRole('button', { name: '发起', exact: true }).focus(); await page.keyboard.press('Shift+Tab'); } },
  'focus-button': { full: true, act: async (page) => { await page.getByRole('button', { name: '拒绝' }).focus(); await page.keyboard.press('Shift+Tab'); } },
  'focus-field': { full: true, act: async (page) => { await page.getByRole('searchbox', { name: '搜索' }).focus(); } },
  signin: { out: true },
};

// ------------------------------------------------------------------------------------------------ the build and its server
const dist = mkdtempSync(join(tmpdir(), 'shell-gallery-'));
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
async function stub(page, c) {
  let written = 0, asked = 0;
  await page.route(/\/(v1|api)\/|shell-config\.json/, async (route) => {
    const path = new URL(route.request().url()).pathname, method = route.request().method();
    const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    const some = (list) => (c.full ? list : []);
    if (c.refuse?.test(path)) return json({ error: { code: 'TARGET_UNAVAILABLE', message: 'x' } }, 502);
    if (path === '/shell-config.json') return json({ devMode: true, version: 'gallery' });
    if (path === '/v1/me') return json({ subject: 'alice', tenant: 't', roles: ['ws-admin'], memory: true, knowledge: true, connections: true, schedules: true });
    if (path === '/v1/workspaces') return json({ workspaces: [{ workspaceId: 'w1', name: 'us-ops', displayName: '美国业务运营' }, { workspaceId: 'w2', name: 'eu-ops', displayName: '欧洲业务' }] });
    if (path === '/v1/workspaces/us-ops') return json({ workspace: { workspaceId: 'w1', name: 'us-ops', displayName: '美国业务运营' }, roles: [], member: true });
    if (path.endsWith('/us-ops/apps')) return json({ apps: APPS });
    if (path.endsWith('/inbox/stream')) return route.fulfill({ status: 200, contentType: 'text/event-stream', body: '' });
    if (path.endsWith('/marks')) return json(ITEMS.find((i) => path.includes(`/${i.itemId}/`)));
    if (path.endsWith('/inbox')) return json({ items: some(ITEMS) });
    if (path.endsWith('/actions/invoke')) return ++asked === 1 ? json({ invocationId: '7f3a91c2-1', app: 'refunds', action: 'approve', status: 'succeeded' }) : json({ error: { code: 'TARGET_UNAVAILABLE', message: 'x' } }, 502);
    if (path.endsWith('/conversations')) return json({ conversations: some(TALKS), deletions: some([{ threadId: 'thr_x', status: 'deleting', requestedAt: NOW }]) });
    if (path.endsWith('/deletion')) return json({ threadId: 'thr_x', status: 'deleting', requestedAt: NOW });
    const talk = /\/threads\/(thr_\d+)\/(messages|runs)$/.exec(path);
    if (talk?.[2] === 'messages') return json({ messages: [{ id: 'm1', role: 'user', content: TALKS.find((t) => t.threadId === talk[1]).title }, { id: 'm2', role: 'assistant', content: '清关平均两天，旺季会到五天。超过五天要升级处理。' }] });
    if (talk?.[2] === 'runs') return json({ runs: [{ runId: 'ws_1', threadId: talk[1], status: 'COMPLETED', createdAt: NOW, finishedAt: NOW }] });
    if (path.endsWith('/files') && method === 'POST') {
      const name = new URL(route.request().url()).searchParams.get('name');
      return name.startsWith('超出') ? json({ error: { code: 'QUOTA', message: 'x' } }, 409) : json({ id: `f${++written}`, name, size: route.request().postDataBuffer().length });
    }
    if (path.endsWith('/files')) return json({ files: [] });
    if (path === '/v1/me/memory') return json({ memories: some(MEMORY) });
    if (path === '/v1/me/connections') return json({ connections: some(CONNECTIONS) });
    if (path === '/v1/me/connections/callback') return json({ error: { code: 'CONNECTION_AUTHORIZATION_DENIED', message: 'access_denied' } }, 403);
    if (path === '/v1/schedules/grant') return json(c.grant ?? CONSENT);
    if (path === '/v1/schedules/grant/finish') return c.grant ? json({ error: { code: 'SCHEDULE_GRANT_DENIED', message: 'x' } }, 400) : json(CONSENT);
    if (path === '/v1/admin/schedules') return json(OVERVIEW);
    if (path.endsWith('/us-ops/schedules')) return json({ schedules: c.tasks ?? some(TASKS) });
    if (path.endsWith('/firings')) return json({ firings: FIRED });
    if (path === '/v1/knowledge/bases') return json({ knowledgeBases: BASES });
    if (path === '/v1/knowledge/reports') return json({ reports: some(REPORTS) });
    if (path === '/v1/knowledge/documents' && method === 'POST') { const n = ++written; return n === 3 ? json({ error: { code: 'INVALID', message: 'text_too_large' } }, 400) : json({ documentId: `new-${n}` }); }
    if (path.endsWith('/original')) return json({ documentId: 'x', ...(path.includes('new-2') ? { duplicateOf: { documentId: 'doc-1', uri: 'kb://policies/制度/人工确认制度.md' } } : {}) });
    if (path === '/v1/knowledge/documents') return json({ documents: some(DOCS) });
    if (path.endsWith('/outline')) return json({ outline: OUTLINE });
    if (path.endsWith('/read')) return json({ package: { items: PASSAGES.map((excerpt) => ({ excerpt })) } });
    if (/^\/v1\/knowledge\/documents\/[^/]+$/.test(path)) return json({ ...DOCS[0], aliases: ['kb://policies/制度/人工确认制度-副本.md'] });
    if (path.endsWith('/members')) return json({ members: MEMBERS });
    if (path === '/api/v1/apps') return json({ releases: RELEASES });
    if (path.endsWith('/installations')) return json({ installations: INSTALLED });
    if (path === '/api/v1/audit') return json({ events: AUDIT });
    return json({ error: { code: 'NOT_FOUND', message: path } }, 404);
  });
}

const browser = await chromium.launch({ executablePath: executable(), args: ['--no-sandbox', '--host-resolver-rules=MAP * ~NOTFOUND , EXCLUDE 127.0.0.1'] });
const problems = [];
let shots = 0;
try {
  for (const [name, c] of Object.entries(CASES)) {
    if (only && !only.includes(name)) continue;
    for (const theme of themes) {
      for (const width of widths) {
        const at = `${name} ${theme} ${width}`;
        const context = await browser.newContext({ viewport: { width, height: 900 }, locale: 'zh-CN', timezoneId: 'Asia/Shanghai', reducedMotion: 'reduce' });
        const page = await context.newPage();
        page.on('console', (m) => { if (m.type() === 'error' && !/status of (4|5)\d\d/.test(m.text())) problems.push(`${at}: ${m.text()}`); });
        await page.clock.setFixedTime(new Date(NOW));
        await page.addInitScript(([t, out]) => { if (!out) sessionStorage.setItem('idp-workspace.token', 'gallery'); localStorage.setItem('idp-workspace.theme', t); }, [theme, c.out]);
        await stub(page, c);
        await page.goto(base + (c.path ?? ''));
        if (c.out) await page.getByRole('button', { name: '登录' }).waitFor();
        else {
          await page.getByRole('button', { name: '管理', exact: true }).waitFor();
          await page.getByRole('button', { name: '知识库管理' }).waitFor();
          if (c.nav) await page.getByRole('button', { name: c.nav, exact: true }).click();
          await page.waitForLoadState('networkidle').catch(() => {});
          await c.act?.(page, width < 900);
        }
        await page.mouse.move(0, 0);
        await page.waitForTimeout(250);
        const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
        if (wide > 0) problems.push(`${at}: the page scrolls sideways by ${wide} px`);
        await page.screenshot({ path: join(out, `${name}-${theme}-${width}.png`), fullPage: !c.chat });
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
for (const p of [...new Set(problems)]) console.log(p);
console.log(`${shots} pictures in ${out}`);
