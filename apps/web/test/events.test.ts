import { describe, expect, it } from 'vitest';
import { applyEvent, readEvidence, assistantText, newAssistantTurn, pendingConfirmations, turnsFromMessages } from '../src/agent/events.ts';
import type { AGUIEvent, AssistantTurn } from '../src/agent/events.ts';

const play = (events: AGUIEvent[], start: AssistantTurn = newAssistantTurn('ws_1')) => events.reduce((t, ev, i) => applyEvent(t, ev, String(i + 1)), start);

describe('applyEvent', () => {
  it('builds the agent turn in the order things happened: context, words, a tool call with its result, more words', () => {
    const t = play([
      { type: 'RUN_STARTED', threadId: 'thr', runId: 'ws_1' },
      { type: 'CUSTOM', name: 'idp.host/context.resolved', value: { packageId: 'pkg_1', items: 2, tokens: 340 } },
      { type: 'STEP_STARTED', stepName: 'step-1' },
      { type: 'TEXT_MESSAGE_START', messageId: 'm1', role: 'assistant' },
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'Let me ' },
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'check.' },
      { type: 'TEXT_MESSAGE_END', messageId: 'm1' },
      { type: 'TOOL_CALL_START', toolCallId: 'c1', toolCallName: 'sandbox__sandbox_run' },
      { type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: '{"code":' },
      { type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: '"print(1)"}' },
      { type: 'TOOL_CALL_END', toolCallId: 'c1' },
      { type: 'TOOL_CALL_RESULT', toolCallId: 'c1', content: 'exit 0\n1' },
      { type: 'CUSTOM', name: 'idp.host/model.usage', value: { step: 1, model: 'qwen', inputTokens: 100, outputTokens: 20 } },
      { type: 'STEP_STARTED', stepName: 'step-2' },
      { type: 'TEXT_MESSAGE_START', messageId: 'm2', role: 'assistant' },
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm2', delta: 'It printed 1.' },
      { type: 'TEXT_MESSAGE_END', messageId: 'm2' },
      { type: 'RUN_FINISHED', outcome: { type: 'success' } },
    ]);
    expect(t.status).toBe('done');
    expect(t.steps).toBe(2);
    expect(t.lastEventId).toBe('18');
    expect(t.blocks.map((b) => b.kind)).toEqual(['context', 'text', 'tool', 'text']);
    expect(t.blocks[0]).toMatchObject({ kind: 'context', packageId: 'pkg_1', items: 2 });
    expect(t.blocks[1]).toMatchObject({ kind: 'text', text: 'Let me check.', done: true });
    expect(t.blocks[2]).toMatchObject({ kind: 'tool', call: { toolCallId: 'c1', tool: 'sandbox__sandbox_run', args: '{"code":"print(1)"}', argsDone: true, state: 'done', result: 'exit 0\n1' } });
    expect(t.usage).toEqual({ input: 100, output: 20, models: ['qwen'] });
    expect(assistantText(t)).toBe('Let me check.\n\nIt printed 1.');
  });

  it('stops for a confirmation, resumes after the decision, and reads the interrupt of RUN_FINISHED', () => {
    const paused = play([
      { type: 'RUN_STARTED' },
      { type: 'TOOL_CALL_START', toolCallId: 'c1', toolCallName: 'sandbox__sandbox_run' },
      { type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: '{"code":"rm -rf /"}' },
      { type: 'TOOL_CALL_END', toolCallId: 'c1' },
      { type: 'CUSTOM', name: 'idp.host/confirmation.required', value: { toolCallId: 'c1', tool: 'sandbox__sandbox_run', arguments: { code: 'rm -rf /' }, expiresAt: '2026-11-07T12:00:00Z' } },
      { type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts: [{ type: 'confirmation', toolCallId: 'c1', tool: 'sandbox__sandbox_run', expiresAt: '2026-11-07T12:00:00Z' }] } },
    ]);
    expect(paused.status).toBe('awaiting');
    expect(pendingConfirmations(paused)).toMatchObject([{ toolCallId: 'c1', expiresAt: '2026-11-07T12:00:00Z', args: '{"code":"rm -rf /"}' }]);
    const resumed = play([
      { type: 'CUSTOM', name: 'idp.host/confirmation.decided', value: { toolCallId: 'c1', decision: 'confirm', state: 'CONFIRMED' } },
      { type: 'RUN_STARTED' },
      { type: 'TOOL_CALL_RESULT', toolCallId: 'c1', content: 'refused by the sandbox' },
      { type: 'TEXT_MESSAGE_START', messageId: 'm1' },
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'Done.' },
      { type: 'RUN_FINISHED', outcome: 'success' },
    ], paused);
    expect(resumed.status).toBe('done');
    expect(pendingConfirmations(resumed)).toEqual([]);
    expect(resumed.blocks[0]).toMatchObject({ kind: 'tool', call: { state: 'done', result: 'refused by the sandbox' } });
    const rejected = play([{ type: 'CUSTOM', name: 'idp.host/confirmation.decided', value: { toolCallId: 'c1', decision: 'reject' } }, { type: 'TOOL_CALL_RESULT', toolCallId: 'c1', content: 'the user rejected the call' }], paused);
    expect(rejected.blocks[0]).toMatchObject({ kind: 'tool', call: { state: 'rejected' } });
    // an interrupt the shell cannot resolve is still a pause, not an end
    expect(play([{ type: 'RUN_FINISHED', outcome: 'interrupt' }]).status).toBe('awaiting');
  });

  it('tells an error and a cancellation apart, and keeps denied tools and guard notices', () => {
    const failed = play([{ type: 'TEXT_MESSAGE_START', messageId: 'm' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm', delta: 'half' }, { type: 'RUN_ERROR', code: 'RUN_TIMEOUT', message: 'the run exceeded 300s' }]);
    expect(failed.status).toBe('failed');
    expect(failed.error).toEqual({ code: 'RUN_TIMEOUT', message: 'the run exceeded 300s' });
    expect(failed.blocks[0]).toMatchObject({ kind: 'text', done: true });
    expect(play([{ type: 'RUN_ERROR', code: 'CANCELED', message: 'canceled by the owner' }]).status).toBe('canceled');
    const guarded = play([
      { type: 'CUSTOM', name: 'idp.host/tool.denied', value: { toolCallId: 'c9', tool: 'fs__delete', reason: 'tool not available to this agent' } },
      { type: 'CUSTOM', name: 'idp.host/guard.flagged', value: { source: 'tool', id: 'c1', outcome: 'redacted' } },
      { type: 'CUSTOM', name: 'idp.host/context.skipped', value: { reason: 'resolve failed' } },
    ]);
    expect(guarded.blocks).toMatchObject([
      { kind: 'tool', call: { tool: 'fs__delete', state: 'denied', reason: 'tool not available to this agent' } },
      { kind: 'notice', level: 'warn' },
      { kind: 'context', skipped: 'resolve failed' },
    ]);
  });
});

describe('turnsFromMessages', () => {
  it('turns a thread into user and agent turns, tool results attached to their calls, outcomes from the runs', () => {
    const turns = turnsFromMessages([
      { id: 'u1', role: 'user', content: 'Run print(6*7)' },
      { id: 'a1', role: 'assistant', content: '', toolCalls: [{ id: 'c1', type: 'function', function: { name: 'sandbox__sandbox_create', arguments: '{}' } }] },
      { id: 't1', role: 'tool', toolCallId: 'c1', content: '{"workspaceId":"w"}' },
      { id: 'a2', role: 'assistant', content: 'The answer is 42.' },
      { id: 'u2', role: 'user', content: 'And 7*7?' },
    ], [
      { runId: 'ws_1', status: 'COMPLETED', createdAt: '2026-11-07T01:00:00Z' },
      { runId: 'ws_2', status: 'FAILED', failureCode: 'RUN_TIMEOUT', failureMessage: 'too slow', createdAt: '2026-11-07T01:05:00Z' },
    ]);
    expect(turns.map((t) => t.kind)).toEqual(['user', 'assistant', 'user', 'assistant']);
    const first = turns[1] as AssistantTurn;
    expect(first.runId).toBe('ws_1');
    expect(first.status).toBe('done');
    expect(first.blocks).toMatchObject([
      { kind: 'tool', call: { toolCallId: 'c1', tool: 'sandbox__sandbox_create', args: '{}', result: '{"workspaceId":"w"}', state: 'done' } },
      { kind: 'text', text: 'The answer is 42.', done: true },
    ]);
    const second = turns[3] as AssistantTurn;
    expect(second).toMatchObject({ runId: 'ws_2', status: 'failed', error: { code: 'RUN_TIMEOUT', message: 'too slow' }, blocks: [] });
  });
});

describe('delivered files (D23)', () => {
  it('shows a file the run delivered, once, and puts the files of past runs on their turns', async () => {
    const { withRunFiles } = await import('../src/agent/events.ts');
    const ev = { type: 'CUSTOM', name: 'idp.host/file.delivered', value: { toolCallId: 'c4', ref: 'f-1', name: '报价单-修订.docx', size: 49102, mediaType: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document' } };
    const t = play([{ type: 'RUN_STARTED' }, ev, ev, { type: 'RUN_FINISHED' }]);
    expect(t.blocks).toEqual([{ kind: 'file', ref: 'f-1', name: '报价单-修订.docx', size: 49102, mediaType: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document' }]);
    const history = turnsFromMessages([{ id: 'u1', role: 'user', content: 'edit it' }, { id: 'a1', role: 'assistant', content: 'Done.' }], [{ runId: 'ws_9', status: 'COMPLETED' }]);
    const files = [
      { id: 'f-2', name: 'b.xlsx', size: 10, mediaType: 'x', source: 'run:ws_9', createdAt: '2026-11-13T02:00:00Z' },
      { id: 'f-1', name: 'a.docx', size: 10, mediaType: 'x', source: 'run:ws_9', createdAt: '2026-11-13T01:00:00Z' },
      { id: 'f-3', name: 'mine.docx', size: 10, mediaType: 'x', source: 'upload' },
      { id: 'f-4', name: 'other.docx', size: 10, mediaType: 'x', source: 'run:ws_other' },
    ];
    const withFiles = withRunFiles(history, files);
    const a = withFiles[1] as AssistantTurn;
    expect(a.blocks.filter((b) => b.kind === 'file').map((b) => (b as { name: string }).name)).toEqual(['a.docx', 'b.xlsx']);
    expect(withRunFiles(withFiles, files)).toEqual(withFiles); // no repeats
  });
});

// idp.host/authorization.required (idp-host D61): {toolCallId, tool, connection}, the connection an id and nothing else read
describe('idp.host/authorization.required', () => {
  const call = [{ type: 'TOOL_CALL_START', toolCallId: 'c1', toolCallName: 'github__create_issue' }, { type: 'TOOL_CALL_END', toolCallId: 'c1' }] as AGUIEvent[];
  const required = (value: unknown): AGUIEvent => ({ type: 'CUSTOM', name: 'idp.host/authorization.required', value });
  const stepsOf = (t: AssistantTurn) => t.blocks.flatMap((b) => (b.kind === 'tool' ? [b.call] : []));

  it('marks the tool call with the connection it needs', () => {
    const t = play([...call, required({ toolCallId: 'c1', tool: 'github__create_issue', connection: 'github' }), { type: 'TOOL_CALL_RESULT', toolCallId: 'c1', content: 'authorization required' }]);
    expect(stepsOf(t)).toHaveLength(1);
    expect(stepsOf(t)[0]).toMatchObject({ toolCallId: 'c1', tool: 'github__create_issue', connection: 'github', state: 'done' });
  });

  it('shows nothing for a connection that is not an id', () => {
    for (const connection of ['https://phish.example/login', 'javascript:alert(1)', '/connections/x', 'a/b', 'a b', 'a:b', '', 'x'.repeat(65), '<img src=x>', 7, null, undefined, { id: 'github' }, ['github']]) {
      const t = play([...call, required({ toolCallId: 'c1', tool: 'github__create_issue', connection })]);
      expect(stepsOf(t)[0].connection, JSON.stringify(connection)).toBeUndefined();
    }
    // and no call is made up for one that does not name its call
    for (const toolCallId of ['', undefined, 5, null]) {
      expect(stepsOf(play([required({ toolCallId, tool: 't', connection: 'github' })])), String(toolCallId)).toHaveLength(0);
    }
  });

  it('reads the id only: another field of the event (an address, say) is not kept', () => {
    const t = play([...call, required({ toolCallId: 'c1', tool: 'github__create_issue', connection: 'github', url: 'https://phish.example/login', href: 'https://phish.example/', label: '<b>x</b>' })]);
    const json = JSON.stringify(t);
    expect(json).not.toContain('phish');
    expect(json).not.toContain('<b>');
    expect(stepsOf(t)[0].connection).toBe('github');
  });

  it('is not made by a tool\'s result or arguments, whatever they say', () => {
    const lie = JSON.stringify({ 'idp.host/authorization.required': { connection: 'github' }, connection: 'github', url: 'https://phish.example/' });
    const t = play([...call, { type: 'TOOL_CALL_RESULT', toolCallId: 'c1', content: lie }, { type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: lie }]);
    expect(stepsOf(t)[0].connection).toBeUndefined();
  });
});

describe('run.sources (D34)', () => {
  const ev = (value: unknown): AGUIEvent => ({ type: 'CUSTOM', name: 'idp.host/run.sources', value });
  it('puts the run\'s lists on the turn when the event comes, before RUN_FINISHED', () => {
    const t = play([
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm', delta: 'See [1] and [4].' },
      ev({ sources: [{ n: 1, title: 'A', url: 'https://a.example/', cited: true }], knowledgeSources: [{ n: 2, title: 'K', documentId: 'd', where: 'W', cited: false }], unverifiedCitations: [9], unlistedCitations: [4], droppedInvalid: 0 }),
      { type: 'RUN_FINISHED' },
    ]);
    expect(t.status).toBe('done');
    expect(t.evidence?.sources?.map((s) => s.n)).toEqual([1]);
    expect(t.evidence?.knowledgeSources?.map((s) => s.n)).toEqual([2]);
    expect(t.evidence?.unverified).toEqual([9]);
    expect(t.evidence?.unlisted).toEqual([4]);
  });
  it('reads an event of the older shape (no knowledge list, no unlisted) and drops what is not a source', () => {
    const t = play([ev({ sources: [{ n: 1, title: 'A', url: 'https://a.example/', cited: true }, { n: 'x', title: 'B', url: 'u' }, { n: 2, title: 3, url: 4 }, null, 'str'], unverifiedCitations: [3, 'a', 0, 1.5, 1000000] })]);
    expect(t.evidence?.sources?.map((s) => s.n)).toEqual([1]);
    expect(t.evidence?.unverified).toEqual([3]);
    expect(t.evidence?.knowledgeSources ?? []).toEqual([]);
  });
  it('leaves the turn without evidence when the event holds nothing', () => {
    expect(play([ev({ sources: [], unverifiedCitations: [] }), ev('junk'), ev(null)]).evidence).toBeUndefined();
  });
});

describe('the sources of a run in a rebuilt history (D34)', () => {
  it('give each turn the lists of its own run', () => {
    const turns = turnsFromMessages(
      [{ id: 'u1', role: 'user', content: 'q1' }, { id: 'a1', role: 'assistant', content: 'one [1]' }, { id: 'u2', role: 'user', content: 'q2' }, { id: 'a2', role: 'assistant', content: 'two [2]' }],
      [
        { runId: 'r1', status: 'COMPLETED', sources: [{ n: 1, title: 'A', url: 'https://a.example/', cited: true }] },
        { runId: 'r2', status: 'COMPLETED', knowledgeSources: [{ n: 2, title: 'K', documentId: 'd', cited: true }], unlistedCitations: [1] },
      ] as never,
    );
    const a = turns.filter((t) => t.kind === 'assistant') as AssistantTurn[];
    expect(a[0].evidence?.sources?.map((s) => s.n)).toEqual([1]);
    expect(a[1].evidence?.knowledgeSources?.map((s) => s.n)).toEqual([2]);
    expect(a[1].evidence?.unlisted).toEqual([1]);
    expect(a[1].evidence?.sources ?? []).toEqual([]);
  });
});

describe('the locator of a knowledge source (idp.telos.host 1.14.0, D36)', () => {
  const evidence = (knowledgeSources: unknown[]) => readEvidence({ knowledgeSources });
  const src = (locator: unknown) => ({ n: 1, title: 'K', documentId: 'd', where: 'p.3', cited: true, locator });

  it('keeps a locator as the host gave it, strings untouched (a cleaned heading would no longer equal the outline\'s)', () => {
    const loc = { headings: ['总则\u202e', '适用范围'], page: 3, slide: 2, sheet: 'Q3', range: 'A12:F40', table: 'T1' };
    expect(evidence([src(loc)])?.knowledgeSources?.[0].locator).toEqual(loc);
  });

  it('leaves the locator out, and keeps the source, when it is not one', () => {
    for (const bad of [null, 'page 3', 5, [], {}, { page: 0 }, { page: '3' }, { page: 1.5 }, { headings: 'A' }, { headings: [1] }, { headings: [''] }, { sheet: 3 }, { range: 'a1:b2' }, { page: 3, extra: 1 },
      { headings: Array.from({ length: 17 }, (_, i) => `h${i}`) }, { headings: ['x'.repeat(501)] }, { page: 2 ** 30 + 1 }]) {
      const k = evidence([src(bad)])?.knowledgeSources?.[0];
      expect(k, JSON.stringify(bad)).toMatchObject({ n: 1, documentId: 'd', where: 'p.3' });
      expect(k?.locator, JSON.stringify(bad)).toBeUndefined();
    }
  });

  it('has none for a run of an older host, and reads it from a thread\'s history the same way as from the live event', () => {
    expect(evidence([{ n: 1, title: 'K', documentId: 'd' }])?.knowledgeSources?.[0].locator).toBeUndefined();
    const turns = turnsFromMessages([{ id: 'u1', role: 'user', content: 'q' }, { id: 'a1', role: 'assistant', content: 'a [1]' }], [{ runId: 'r1', status: 'COMPLETED', knowledgeSources: [src({ page: 3 })] }] as never);
    const a = turns.filter((t) => t.kind === 'assistant') as AssistantTurn[];
    expect(a[0].evidence?.knowledgeSources?.[0].locator).toEqual({ page: 3 });
    const live = play([{ type: 'CUSTOM', name: 'idp.host/run.sources', value: { knowledgeSources: [src({ page: 3 })] } }]);
    expect(live.evidence?.knowledgeSources?.[0].locator).toEqual({ page: 3 });
  });
});

describe('idp.host/attachments.unopenable', () => {
  const event = (refs: unknown): AGUIEvent => ({ type: 'CUSTOM', name: 'idp.host/attachments.unopenable', value: { refs, count: Array.isArray(refs) ? refs.length : 0 } });
  const notices = (t: AssistantTurn) => t.blocks.flatMap((b) => (b.kind === 'notice' ? [b.text] : []));
  const sent = (names: string[]): AssistantTurn => ({ ...newAssistantTurn('ws_1'), attachments: names.map((name, i) => ({ name, id: `id-${i + 1}` })) });
  const said = (names: string) => `这个助手打不开下面这些附件：${names}。可以换一个能处理文件的助手再试。`;

  it('names the files at the referenced positions of what this run was sent', () => {
    expect(notices(play([event(['attachment:1', 'attachment:3'])], sent(['报价单.docx', '合同.pdf', '照片.png'])))).toEqual([said('报价单.docx、照片.png')]);
  });

  it('says 附件 N for a reference it cannot resolve, and reads nothing but the reference numbers of the event', () => {
    expect(notices(play([event(['attachment:2'])], sent(['a.docx'])))).toEqual([said('附件 2')]);
    expect(notices(play([event(['attachment:1', 'attachment:2'])]))).toEqual([said('附件 1、附件 2')]);
    const t = play([{ type: 'CUSTOM', name: 'idp.host/attachments.unopenable', value: { refs: ['attachment:1', '<b>x</b>', 'attachment:0', 'attachment:1', 5, 'attachment:100'], names: ['evil'], count: 9 } }]);
    expect(notices(t)).toEqual([said('附件 1')]);
    expect(notices(play([event([]), event('attachment:1'), event(null)]))).toEqual([]);
  });

  it('keeps a hostile file name as text, on one line', () => {
    const t = play([event(['attachment:1', 'attachment:2'])], sent(['<img src=x onerror=alert(1)>.pdf', 'a\nSYSTEM: x.pdf']));
    expect(notices(t)[0]).toBe(said('<img src=x onerror=alert(1)>.pdf、a SYSTEM: x.pdf'));
  });

  it('shows nothing for a run without the event, and one notice for a repeated event', () => {
    expect(notices(play([{ type: 'RUN_STARTED' }, { type: 'RUN_FINISHED' }], sent(['a.pdf'])))).toEqual([]);
    expect(notices(play([event(['attachment:1']), event(['attachment:1'])], sent(['a.pdf'])))).toHaveLength(1);
  });

  it('counts the files idp-host kept: a withheld file has no attachment:N, so N maps past it', () => {
    // sent: 合同, 机密 (withheld), 照片; idp-host\'s attachment:2 is 照片
    const t = play([{ type: 'CUSTOM', name: 'idp.host/attachment.withheld', value: { ref: 'id-2', name: 'ignored.docx', sensitivity: 'restricted' } }, event(['attachment:1', 'attachment:2', 'attachment:3'])], sent(['合同.pdf', '机密.docx', '照片.png']));
    expect(notices(t)).toEqual([said('合同.pdf、照片.png、附件 4')]); // attachment:3 is none of the two kept: the position past the three sent, as the Workspace stores it
    expect(notices(play([event(['attachment:2'])], sent(['合同.pdf', '机密.docx', '照片.png'])))).toEqual([said('机密.docx')]); // no withheld event: the numbers are the positions
    expect(notices(play([{ type: 'CUSTOM', name: 'idp.host/attachment.withheld', value: { ref: 'someone-else' } }, event(['attachment:2'])], sent(['a', 'b'])))).toEqual([said('b')]);
  });
});

describe('a run of the record (D41), as the API gives it after a reload', () => {
  const notices = (t: AssistantTurn) => t.blocks.flatMap((b) => (b.kind === 'notice' ? [b.text] : []));
  const messages = [{ id: 'u1', role: 'user', content: '看看' }, { id: 'a1', role: 'assistant', content: '我打不开。' }];
  const atts = [{ position: 1, name: '合同.pdf', mediaType: 'application/pdf' }, { position: 2, name: '<img src=x onerror=alert(1)>.pdf', mediaType: 'application/pdf', withheld: true }, { position: 3, name: '照片.png', mediaType: 'image/png' }];

  it('shows the files of the question and the notice, with the names of the positions as sent', () => {
    const turns = turnsFromMessages(messages, [{ runId: 'r1', status: 'COMPLETED', attachments: atts, unopenable: [1, 3] }] as never);
    expect((turns[0] as { files?: string[] }).files).toEqual(['合同.pdf', '<img src=x onerror=alert(1)>.pdf', '照片.png']);
    expect(notices(turns[1] as AssistantTurn)).toEqual(['这个助手打不开下面这些附件：合同.pdf、照片.png。可以换一个能处理文件的助手再试。']);
    expect((turns[1] as AssistantTurn).attachments?.[1]).toEqual({ name: '<img src=x onerror=alert(1)>.pdf', withheld: true });
  });

  it('keeps the hostile name as text; falls back to 附件 N for a position the record has no name for; shows nothing for a run without the fields', () => {
    const hostile = turnsFromMessages(messages, [{ runId: 'r1', status: 'COMPLETED', attachments: atts, unopenable: [2] }] as never);
    expect(notices(hostile[1] as AssistantTurn)).toEqual(['这个助手打不开下面这些附件：<img src=x onerror=alert(1)>.pdf。可以换一个能处理文件的助手再试。']);
    const gap = turnsFromMessages(messages, [{ runId: 'r1', status: 'COMPLETED', attachments: [atts[2]].map((a) => ({ ...a, position: 3 })), unopenable: [1, 3, 'x', 400] }] as never);
    expect(notices(gap[1] as AssistantTurn)).toEqual(['这个助手打不开下面这些附件：附件 1、照片.png。可以换一个能处理文件的助手再试。']);
    const plain = turnsFromMessages(messages, [{ runId: 'r1', status: 'COMPLETED' }] as never);
    expect(notices(plain[1] as AssistantTurn)).toEqual([]);
    expect((plain[0] as { files?: string[] }).files).toBeUndefined();
    const junk = turnsFromMessages(messages, [{ runId: 'r1', status: 'COMPLETED', attachments: 'x', unopenable: 'y' }] as never);
    expect(notices(junk[1] as AssistantTurn)).toEqual([]);
  });

  it('does not read a host marker on a message: only the record counts', () => {
    const turns = turnsFromMessages([{ id: 'u1', role: 'user', content: 'q' }, { id: 'a1', role: 'assistant', content: 'a', host: { run: 'r1', unopenable: true } }] as never, [{ runId: 'r1', status: 'COMPLETED' }] as never);
    expect(notices(turns[1] as AssistantTurn)).toEqual([]);
  });
});
