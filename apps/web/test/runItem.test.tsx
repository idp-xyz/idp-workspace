// The words of a run's item (ADR-0001 D68). The items are those the run follower writes: internal/runs/testdata/run_items.json is written and compared
// by the Go tests (items_test.go), and read here, so neither side changes a form without the other.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { Markdown } from '../src/agent/markdown.tsx';
import type { Api } from '../src/api.ts';
import { Inbox } from '../src/Inbox.tsx';
import { runWords } from '../src/runItem.ts';
import type { InboxItem } from '../src/types.ts';

const fixture = JSON.parse(readFileSync(join(process.cwd(), '../../internal/runs/testdata/run_items.json'), 'utf8')) as { name: string; title: string; summary: string }[];
const AT = '2026-12-22T03:47:14Z';
const run = (title: string, summary: string | undefined, extra: Partial<InboxItem> = {}): InboxItem => ({ itemId: 'i1', workspaceId: 'w1', producer: 'idp-workspace', externalRef: 'run:run_1', kind: 'run', title, summary, ref: { system: 'host', kind: 'run', id: 'run_1' }, priority: 'normal', actions: [], entities: [], status: 'open', version: 1, createdAt: AT, updatedAt: AT, ...extra });
const inbox = (...items: InboxItem[]) => render(<Inbox api={{} as Api} ws={{ workspaceId: 'w1', name: 'ops', displayName: 'Ops' }} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} items={items} />).container;
/** what the member reads: the badge, then the lines */
const read = (c: Element) => [c.querySelector('.state')?.textContent, ...[...c.querySelectorAll('.summary p')].map((p) => p.textContent)];

const FILES = '交付了文件：报价单, 修订.docx, 清单.xlsx';
const WAITS = '，等你确认。在对话中打开后可以允许或拒绝。';
const LOST = '没能跟上这次运行，结果请在对话中打开查看。';
const EXPECTED: Record<string, (string | undefined)[]> = {
  running: ['运行中'],
  'awaiting confirmation until a time': ['等待确认', `智能体要调用 minimal__echo${WAITS}`],
  'awaiting confirmation of two tools': ['等待确认', `智能体要调用 orders__hold, orders__refund${WAITS}`],
  'awaiting confirmation of a tool without a name': ['等待确认', `智能体要调用 一个工具${WAITS}`],
  'waiting for input': ['等待输入', '这次运行在等一个这里给不了的输入。'],
  'waiting for an answer until a time': ['等待输入', '智能体问了你 2 个问题，等你回答。在对话中打开后可以回答。'],
  'waiting for an answer to one question': ['等待输入', '智能体问了你 1 个问题，等你回答。在对话中打开后可以回答。'],
  'awaiting confirmation beside a question': ['等待确认', `智能体要调用 orders__hold${WAITS}`],
  finished: ['已完成', 'Order 1001 waits for customs.'],
  'finished with files': ['已完成', FILES, 'Two files.', 'Please check them.'],
  'finished without a text answer': ['已完成', '运行结束，没有文字回答。'],
  'finished with files and without a text answer': ['已完成', FILES, '运行结束，没有文字回答。'],
  'finished with a surface': ['已完成', '生成了一个界面'],
  'finished with a surface and files': ['已完成', FILES, '生成了一个界面'],
  'failed with a code': ['失败', '模型调用失败：the provider answered 503'],
  'failed with a code and files': ['失败', FILES, '模型调用失败：the provider answered 503'],
  'failed with a code of the surface': ['失败', '这个界面的数据没能取到，请稍后再试'],
  'failed with a code alone': ['失败', '智能体超过了运行时限'],
  'failed without a code': ['失败', 'something at 目标系统 broke'],
  'failed without a word': ['失败', '运行失败'],
  'result unavailable': ['结果不可用', LOST],
  'result unavailable with files': ['结果不可用', FILES, LOST],
  'result unavailable, the run is gone': ['结果不可用', LOST],
  'awaiting confirmation, the old sentence': ['等待确认', `智能体要调用 minimal__echo${WAITS}`],
  'awaiting confirmation until a time, the old sentence': ['等待确认', `智能体要调用 minimal__echo${WAITS}`],
};

describe('the words of a run item', () => {
  it('there is an expectation for every item the follower writes', () => expect(fixture.map((f) => f.name)).toEqual(Object.keys(EXPECTED)));
  for (const f of fixture) it(f.name, () => {
    const c = inbox(run(f.title, f.summary));
    expect(read(c)).toEqual(EXPECTED[f.name]);
    expect(c.querySelector('.item strong')!.textContent).toBe('问订单助手');
  });
  it('the answer is Markdown, nothing else is', () => {
    expect(inbox(run('T — finished', 'It is **late**.')).querySelector('.summary strong')!.textContent).toBe('late');
    cleanup();
    for (const [state, summary] of [['running', '**x** [y](https://a.example/)'], ['awaiting confirmation', '**x** [y](https://a.example/)'], ['failed', 'NEW_CODE **x** [y](u)'], ['finished', 'Files delivered: **x**, [y](https://a.example/).docx']]) {
      const c = inbox(run(`T — ${state}`, summary));
      expect(c.querySelector('.summary :is(strong, a, img)'), state).toBeNull();
      expect(c.querySelector('.summary')!.textContent, state).toContain('**x**');
      cleanup();
    }
  });
  it('a form that is not known stays as it came, and an item without a state too', () => {
    expect(runWords(run('T — awaiting confirmation', 'Something new.'))).toEqual({ files: undefined, text: 'Something new.' });
    expect(runWords(run('[erased]', ''))).toBeUndefined();
    expect(runWords(run('T — failed', 'https://host.internal/v1 is down'))!.text).toBe('目标系统 is down');
    expect(runWords(run('T — finished', 'Files delivered: a.docx'))).toEqual({ files: 'a.docx', answer: '' }); // cut inside the list
  });
  it('the item of another producer, or about something else, is shown as it came', () => {
    for (const extra of [{ producer: 'svc-crm' }, { ref: { system: 'eer', kind: 'run', id: 'x' } }, { ref: { system: 'host', kind: 'thread', id: 'x' } }] as Partial<InboxItem>[]) for (const f of fixture) {
      if (!f.summary) continue;
      const c = inbox(run(f.title, f.summary, extra));
      const summary = c.querySelector('.summary')!.innerHTML;
      cleanup();
      expect(summary, f.name).toBe(render(<Markdown text={f.summary} />).container.innerHTML);
      cleanup();
    }
  });
  it('the search finds an item by the words it is shown in, and by those it came with', () => {
    const c = inbox(run('A — failed', 'surface.fetch_failed x', { itemId: 'a' }), run('B — finished', 'Files delivered: 报价单.docx\n\nok', { itemId: 'b' }), run('C — awaiting confirmation', fixture[1].summary, { itemId: 'c' }));
    const found = (q: string) => { fireEvent.change(screen.getByLabelText('搜索'), { target: { value: q } }); return [...c.querySelectorAll('.item strong')].map((s) => s.textContent).join(''); };
    expect(found('没能取到')).toBe('A');
    expect(found('交付了文件：报价')).toBe('B');
    expect(found('等你确认')).toBe('C');
    expect(found('失败')).toBe('A');
    expect(found('minimal__ECHO')).toBe('C');
    expect(found('fetch_failed')).toBe('A');
    expect(found('等一个这里')).toBe('');
  });
});
