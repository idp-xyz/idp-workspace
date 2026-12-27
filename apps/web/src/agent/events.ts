// What the shell shows of a conversation with an agent (ADR-0001 D22): the turns of an idp-host thread,
// built from the thread's messages (history) and from a run's AG-UI events as they arrive (live). Pure
// functions: a reducer over events and a builder over messages, so that the rendering is testable
// without a browser and the event vocabulary of idp-host is read in one place.

import { CONNECTION_ID } from '../connectionId.ts';
import type { Asked } from './browse.ts';
import { hasOwnCard } from './forms.ts';
import { readLocator } from '../locator.ts';
import type { KbLocator, KnowledgeSource, RunEvidence, RunSource } from '../types.ts';

export interface AGUIEvent { type: string; [k: string]: unknown }

export interface HostMessage {
  id: string;
  role: 'user' | 'assistant' | 'tool' | 'system' | string;
  content?: string;
  name?: string;
  toolCalls?: { id: string; type?: string; function: { name: string; arguments: string } }[];
  toolCallId?: string;
  error?: string;
  /** idp.telos.host 1.16.0: "activity" marks the message an activity-delivery run left (content is the activity's JSON text): it is not the agent's words and is not shown (D31 will render activities); the shell never sends it back.
   * 1.25.0: "interjection" marks what the member said while the run went on: it opens no turn (D122) */
  kind?: string;
  activityType?: string;
}
export interface HostRun {
  runId: string; threadId?: string; status: string; failureCode?: string; failureMessage?: string;
  contextPackageId?: string; createdAt?: string; finishedAt?: string; cancelRequested?: boolean;
  sources?: unknown; knowledgeSources?: unknown; unverifiedCitations?: unknown; unlistedCitations?: unknown;
  /** what the Workspace sent with the run (D41), in the order sent; absent for a run that had no files. idp-host does not keep the names where the page can read them */
  attachments?: unknown;
  /** the positions (as sent) of the attachments the assistant could not open (D41) */
  unopenable?: unknown;
  /** once the run has ended: what the member said to it and no step took, [{messageId, content, createdAt}] (idp.telos.host 1.25.0) */
  undeliveredMessages?: unknown;
}
export interface HostToolCall {
  runId: string; toolCallId: string; tool: string; arguments?: string; state: string;
  confirmationExpiresAt?: string; decidedBy?: string; result?: string; isError?: boolean;
}

export type ToolState = 'running' | 'pending' | 'asking' | 'confirmed' | 'rejected' | 'expired' | 'denied' | 'done' | 'failed' | 'unanswered';
export interface ToolStep {
  toolCallId: string;
  tool: string;
  args: string;
  argsDone: boolean;
  state: ToolState;
  result?: string;
  isError?: boolean;
  expiresAt?: string;
  reason?: string;
  decidedBy?: string;
  /** of a call that opens an address (D105) or submits a form (D110): what idp-host said when it asked the member, which is what the card shows */
  asked?: Asked;
  /** the connection the tool needs the member to connect first (idp.host/authorization.required): only an id that passed CONNECTION_ID */
  connection?: string;
}
export type Block =
  | { kind: 'text'; id: string; text: string; done: boolean }
  | { kind: 'tool'; call: ToolStep }
  | { kind: 'context'; packageId?: string; items?: number; tokens?: number; skipped?: string; stale?: string }
  | { kind: 'notice'; level: 'info' | 'warn'; text: string; id?: string }
  | { kind: 'file'; ref: string; name: string; size: number; mediaType: string }
  | ({ kind: 'said' } & Said)
  | SurfaceBlockOfTurn;

/** a surface the run sent (activity type a2ui-surface), at most one in a turn; the event is kept as it came and read strictly where it is drawn (D45).
 * asOf is when the run ended, or when its data was refreshed: absent while it runs. bound is what idp-host says beside it, of which inputs and refresh
 * are read where it is drawn (D55). restore is set in the history, until the surface has been read again (D47). */
export interface SurfaceBlockOfTurn { kind: 'surface'; runId: string; event?: AGUIEvent; bound?: unknown; asOf?: string; restore?: 'loading' | 'older' | 'unavailable' }
export type SurfacePatch = Partial<Pick<SurfaceBlockOfTurn, 'event' | 'bound' | 'asOf' | 'restore'>>;

const SURFACE = 'a2ui-surface';
const isSurface = (b: Block): b is SurfaceBlockOfTurn => b.kind === 'surface';
const withoutSurface = (t: AssistantTurn): AssistantTurn => (t.blocks.some(isSurface) ? { ...t, blocks: t.blocks.filter((b) => !isSurface(b)) } : t);

function withSurface(t: AssistantTurn, block: SurfaceBlockOfTurn): AssistantTurn {
  return t.blocks.some(isSurface) ? { ...t, blocks: t.blocks.map((b) => (isSurface(b) ? block : b)) } : { ...t, blocks: [...t.blocks, block] };
}

/** writes what was read again of a run's surface to the block of that run, wherever it is; a run that is not on the page changes nothing */
export function putSurface(turns: Turn[], runId: string, patch: SurfacePatch): Turn[] {
  return turns.map((t) => (t.kind === 'assistant' && t.blocks.some((b) => isSurface(b) && b.runId === runId)
    ? { ...t, blocks: t.blocks.map((b) => (isSurface(b) && b.runId === runId ? { ...b, ...patch } : b)) } : t));
}

/** what the member said to the run while it went on (D122), by idp-host's message id. A block of the turn once a step has taken it, where that step began */
export interface Said { id: string; text: string }

export type RunStatus = 'queued' | 'running' | 'awaiting' | 'done' | 'failed' | 'canceled';
export interface Usage { input: number; output: number; models: string[] }
export interface AssistantTurn {
  kind: 'assistant';
  runId: string;
  status: RunStatus;
  blocks: Block[];
  steps: number;
  usage?: Usage;
  error?: { code: string; message: string };
  /** the page has lost the run (D76): what it says of it. The run may go on, so the status stays */
  lost?: string;
  /** what the answer cites (D34): from the run.sources event or the run's representation; absent when the run has none */
  evidence?: RunEvidence;
  /** the files the member attached to this run, in the order sent (index + 1 is the position): from this page's own send, or from the run's record (D41) */
  attachments?: SentFile[];
  /** what the member said to the run and no step has taken, in order; a run that has ended did not get it (D122) */
  waiting?: Said[];
  /** the runs of the sub-agents it waits for */
  children?: string[];
  /** the last event the turn holds: where its run is read on from */
  lastEventId: string;
}
/** a file sent with a run: its name; its id when this page sent it; withheld when idp-host held it back (its attachment:N numbers count the files it kept) */
export interface SentFile { name: string; id?: string; withheld?: boolean }
export interface UserTurn { kind: 'user'; id: string; text: string; files?: string[] }
export type Turn = UserTurn | AssistantTurn;

export function newAssistantTurn(runId: string, status: RunStatus = 'queued'): AssistantTurn {
  return { kind: 'assistant', runId, status, blocks: [], steps: 0, lastEventId: '' };
}

const str = (v: unknown): string => (typeof v === 'string' ? v : v === undefined || v === null ? '' : typeof v === 'object' ? JSON.stringify(v) : String(v));
const num = (v: unknown): number => (typeof v === 'number' && Number.isFinite(v) ? v : 0);

function withTool(turn: AssistantTurn, toolCallId: string, tool: string, update: (c: ToolStep) => ToolStep): AssistantTurn {
  const i = turn.blocks.findIndex((b) => b.kind === 'tool' && b.call.toolCallId === toolCallId);
  const blocks = turn.blocks.slice();
  if (i >= 0) {
    const b = blocks[i] as Extract<Block, { kind: 'tool' }>;
    blocks[i] = { kind: 'tool', call: update({ ...b.call, tool: b.call.tool || tool }) };
  } else {
    blocks.push({ kind: 'tool', call: update({ toolCallId, tool, args: '', argsDone: false, state: 'running' }) });
  }
  return { ...turn, blocks };
}

function withText(turn: AssistantTurn, id: string, f: (t: Extract<Block, { kind: 'text' }>) => Extract<Block, { kind: 'text' }>, create: boolean): AssistantTurn {
  let i = turn.blocks.findIndex((b) => b.kind === 'text' && b.id === id);
  if (i < 0 && !id) for (let j = turn.blocks.length - 1; j >= 0; j--) if (turn.blocks[j].kind === 'text' && !(turn.blocks[j] as { done: boolean }).done) { i = j; break; }
  const blocks = turn.blocks.slice();
  if (i >= 0) blocks[i] = f(blocks[i] as Extract<Block, { kind: 'text' }>);
  else if (create) blocks.push(f({ kind: 'text', id, text: '', done: false }));
  return { ...turn, blocks };
}

/** what a call that waits for the member takes from the request (or from the interrupt that ends the stream). For a call that opens an address
 * or submits a form idp-host's word counts, never what the model was heard to write: its name, and the arguments that will be carried out (D105, D110) */
function request(c: ToolStep, v: Record<string, unknown>): Partial<ToolStep> {
  const tool = str(v.tool) || c.tool;
  const same = { argsDone: true, expiresAt: str(v.expiresAt) || c.expiresAt };
  return hasOwnCard(tool) || hasOwnCard(c.tool) ? { ...same, tool, args: str(v.arguments), asked: v } : { ...same, args: c.args || str(v.arguments) };
}

/** the tool with which an agent asks the member (D126), by the whole name */
export const ASK = 'member__ask';

/** a call that waits for the member's answer: what idp-host asks counts, not what the model was heard to write */
const question = (c: ToolStep, v: Record<string, unknown>): ToolStep => ({ ...c, argsDone: true, args: JSON.stringify({ questions: v.questions }), expiresAt: str(v.expiresAt), state: 'asking' });

/** one of the things the turn waited for is settled: the run goes on when it was the last */
const goesOn = (t: AssistantTurn): AssistantTurn => ({ ...t, status: pendingConfirmations(t).length || openQuestions(t).length ? 'awaiting' : 'running' });

function closeText(turn: AssistantTurn): AssistantTurn {
  return { ...turn, blocks: turn.blocks.map((b) => (b.kind === 'text' && !b.done ? { ...b, done: true } : b)) };
}

/** adds what the member said to what waits, unless the turn has it: the answer to the request and the event both tell of it, and events are told again */
export function withSaid(t: AssistantTurn, said: Said): AssistantTurn {
  if (!said.id || t.waiting?.some((w) => w.id === said.id) || t.blocks.some((b) => b.kind === 'said' && b.id === said.id)) return t;
  return { ...t, waiting: [...(t.waiting ?? []), said] };
}

/** the calls of a run that has ended: one without a result was not carried out (D122) */
const settled = (t: AssistantTurn): AssistantTurn => ({ ...t, blocks: t.blocks.map((b) => (b.kind === 'tool' && b.call.result === undefined && ['running', 'pending', 'asking', 'confirmed'].includes(b.call.state)
  ? { kind: 'tool', call: { ...b.call, state: 'unanswered' } } : b)) });

/** the interrupts of a RUN_FINISHED outcome ({"type":"interrupt","interrupts":[…]} or the bare string), or null when the run ended */
export function interruptsOf(outcome: unknown): Record<string, unknown>[] | null {
  if (outcome === 'interrupt') return [];
  if (typeof outcome === 'object' && outcome !== null && (outcome as { type?: string }).type === 'interrupt') {
    const list = (outcome as { interrupts?: unknown }).interrupts;
    return Array.isArray(list) ? (list as Record<string, unknown>[]) : [];
  }
  return null;
}

/** applies one AG-UI event of the turn's run; id is the event's SSE id when it came from a stream */
export function applyEvent(turn: AssistantTurn, ev: AGUIEvent, id = ''): AssistantTurn {
  let t: AssistantTurn = id ? { ...turn, lastEventId: id } : turn;
  switch (ev.type) {
    case 'RUN_STARTED':
      return { ...t, status: t.status === 'awaiting' ? 'running' : t.status === 'queued' ? 'running' : t.status };
    case 'STEP_STARTED':
      // a step after the sources were told: the run went on after an answer, and what it says now has not been compared with them (D122)
      return { ...t, steps: t.steps + 1, evidence: t.evidence?.provisional ? t.evidence : unchecked(t.evidence) };
    case 'TEXT_MESSAGE_START':
      if (ev.role && ev.role !== 'assistant') return t;
      return withText(t, str(ev.messageId), (b) => b, true);
    case 'TEXT_MESSAGE_CONTENT':
      return withText(t, str(ev.messageId), (b) => ({ ...b, text: b.text + str(ev.delta) }), true);
    case 'TEXT_MESSAGE_END':
      return withText(t, str(ev.messageId), (b) => ({ ...b, done: true }), false);
    case 'TOOL_CALL_START':
      return withTool(closeText(t), str(ev.toolCallId), str(ev.toolCallName), (c) => c);
    case 'TOOL_CALL_ARGS':
      return withTool(t, str(ev.toolCallId), '', (c) => ({ ...c, args: c.args + str(ev.delta) }));
    case 'TOOL_CALL_END':
      return withTool(t, str(ev.toolCallId), '', (c) => ({ ...c, argsDone: true }));
    case 'TOOL_CALL_RESULT':
      return withTool(t, str(ev.toolCallId), '', (c) => ({ ...c, argsDone: true, result: str(ev.content),
        state: c.state === 'rejected' || c.state === 'denied' || c.state === 'expired' ? c.state : 'done' }));
    case 'CUSTOM':
      return custom(t, str(ev.name), (ev.value ?? ev) as Record<string, unknown>);
    case 'RUN_FINISHED': {
      const interrupts = interruptsOf(ev.outcome);
      t = closeText(t);
      if (interrupts === null) {
        t = settled(t);
        const at = typeof ev.timestamp === 'number' && Number.isFinite(ev.timestamp) ? new Date(ev.timestamp) : new Date();
        return { ...t, status: 'done', blocks: t.blocks.map((b) => (isSurface(b) ? { ...b, asOf: at.toISOString() } : b)) };
      }
      for (const it of interrupts) {
        if (it.type === 'question') t = withTool(t, str(it.toolCallId), str(it.tool), (c) => (c.state === 'running' ? question(c, it) : c));
        if (it.type !== 'confirmation') continue;
        // the interrupt does not say what the run has read: it stands in for a request that did not come, and never replaces one
        t = withTool(t, str(it.toolCallId), str(it.tool), (c) => ({ ...c, ...(c.asked ? {} : request(c, it)), state: c.state === 'running' || c.state === 'pending' ? 'pending' : c.state }));
      }
      return { ...t, status: 'awaiting' };
    }
    case 'RUN_ERROR': {
      const code = str(ev.code);
      return { ...withoutSurface(settled(closeText(t))), status: code === 'CANCELED' ? 'canceled' : 'failed', error: { code, message: str(ev.message) }, evidence: unchecked(t.evidence) };
    }
    // ACTIVITY_SNAPSHOT: only a surface is shown (D38 as revised, D45); any other activity is an event this shell does not know (D31)
    case 'ACTIVITY_SNAPSHOT':
      return ev.activityType === SURFACE ? withSurface(t, { kind: 'surface', runId: t.runId, event: ev }) : t;
    default:
      return t;
  }
}

const ANSWERED = 'idp.host/question.answered';
/** the event of an answer, for the page to tell itself of its own */
export const answeredEvent = (toolCallId: string): AGUIEvent => ({ type: 'CUSTOM', name: ANSWERED, value: { toolCallId } });

function custom(t: AssistantTurn, name: string, v: Record<string, unknown>): AssistantTurn {
  switch (name) {
    case 'idp.host/confirmation.required':
      return { ...withTool(closeText(t), str(v.toolCallId), str(v.tool), (c) => ({ ...c, ...request(c, v), state: 'pending' })), status: 'awaiting' };
    case 'idp.host/confirmation.decided': {
      const decision = str(v.decision), state = str(v.state);
      return goesOn(withTool(t, str(v.toolCallId), str(v.tool), (c) => ({ ...c, decidedBy: str(v.decidedBy) || c.decidedBy,
        state: decision === 'reject' || state === 'REJECTED' ? 'rejected' : state === 'EXPIRED' ? 'expired' : 'confirmed' })));
    }
    case 'idp.host/question.asked':
      return { ...withTool(closeText(t), str(v.toolCallId), str(v.tool), (c) => question(c, v)), status: 'awaiting' };
    case ANSWERED: // the page says it too, when idp-host has taken its answer: told again, it changes nothing
      return openQuestions(t).some((c) => c.toolCallId === v.toolCallId) ? goesOn(withTool(t, str(v.toolCallId), '', (c) => ({ ...c, state: v.outcome === 'expired' ? 'expired' : 'done' }))) : t;
    case 'idp.host/authorization.required': {
      // D61: {toolCallId, tool, connection} and nothing else is read. The connection is an id, never an address: anything that is
      // not one (another type, a url, a path, markup) is no prompt; any other field of the event (a url, say) is not looked at.
      const id = v.connection, call = v.toolCallId;
      if (typeof id !== 'string' || !CONNECTION_ID.test(id) || typeof call !== 'string' || call === '') return t;
      return withTool(t, call, str(v.tool), (c) => ({ ...c, connection: id }));
    }
    case 'idp.host/tool.denied':
      return withTool(t, str(v.toolCallId), str(v.tool), (c) => ({ ...c, state: 'denied', argsDone: true, reason: str(v.reason) }));
    case 'idp.host/context.resolved':
      return { ...t, blocks: [...t.blocks, { kind: 'context', packageId: str(v.packageId), items: num(v.items), tokens: num(v.tokens) }] };
    case 'idp.host/context.skipped':
      return { ...t, blocks: [...t.blocks, { kind: 'context', skipped: str(v.reason) || 'skipped' }] };
    case 'idp.host/context.stale':
      return { ...t, blocks: [...t.blocks, { kind: 'context', stale: str(v.reason) || 'stale' }] };
    case 'idp.host/message.received':
      return withSaid(t, { id: str(v.messageId), text: str(v.content) });
    case 'idp.host/message.delivered': {
      const said = t.waiting?.find((w) => w.id === v.messageId);
      return said ? { ...t, waiting: t.waiting?.filter((w) => w !== said), blocks: [...t.blocks, { kind: 'said', ...said }] } : t;
    }
    case 'idp.host/run.sources': // D34: before RUN_FINISHED, and before an answer the run goes on after (D122): the last one counts; what was not checked never outlives it (D84)
      return { ...t, evidence: readEvidence({ sources: v.sources, knowledgeSources: v.knowledgeSources, unverified: v.unverifiedCitations, unlisted: v.unlistedCitations }) ?? (t.evidence?.provisional ? undefined : t.evidence) };
    case 'idp.host/surface.bound': // comes after the snapshot it is about
      return { ...t, blocks: t.blocks.map((b) => (isSurface(b) ? { ...b, bound: v } : b)) };
    case 'idp.host/model.usage': {
      const input = num(v.inputTokens ?? v.promptTokens ?? v.input), output = num(v.outputTokens ?? v.completionTokens ?? v.output);
      const model = str(v.model);
      const u = t.usage ?? { input: 0, output: 0, models: [] };
      return { ...t, usage: { input: u.input + input, output: u.output + output, models: model && !u.models.includes(model) ? [...u.models, model] : u.models } };
    }
    case 'idp.host/guard.flagged':
      return { ...t, blocks: [...t.blocks, { kind: 'notice', level: 'warn', text: `输入护栏：${str(v.source)} ${str(v.outcome)}${v.findings ? ' · ' + str(v.findings) : ''}` }] };
    case 'idp.host/guard.blocked':
      return { ...t, blocks: [...t.blocks, { kind: 'notice', level: 'warn', text: `输出被护栏拦下：${str(v.rule)}${v.detail ? ' · ' + str(v.detail) : ''}` }] };
    case 'idp.host/subagent.started':
      return { ...t, ...(str(v.runId) ? { children: [...(t.children ?? []), str(v.runId)] } : {}), blocks: [...t.blocks, { kind: 'notice', level: 'info', text: `委派给子智能体 ${str(v.agent ?? v.agentId ?? v.childRunId)}` }] };
    case 'idp.host/attachment.withheld': // D43 of idp-host: the file (by the id this page sent) is not among the run's attachments, which idp-host numbers without it
      return typeof v.ref === 'string' && t.attachments?.some((a) => a.id === v.ref)
        ? { ...t, attachments: t.attachments.map((a) => (a.id === v.ref ? { ...a, withheld: true } : a)) } : t;
    case 'idp.host/attachments.unopenable': // D226: once per run; references only, never names
      return unopenableNotice(t, hostRefs(v.refs).map((n) => sentPosition(t.attachments, n)));
    case 'idp.host/file.delivered': // D23: a file the run delivered to the member
      if (!str(v.ref) || t.blocks.some((b) => b.kind === 'file' && b.ref === str(v.ref))) return t;
      return { ...t, blocks: [...t.blocks, { kind: 'file', ref: str(v.ref), name: str(v.name) || 'file', size: num(v.size), mediaType: str(v.mediaType) }] };
    case 'idp.host/subagent.finished':
      return { ...t, children: t.children?.filter((c) => c !== v.runId), blocks: [...t.blocks, { kind: 'notice', level: 'info', text: `子智能体完成${v.status ? '：' + str(v.status) : ''}` }] };
    default:
      return t;
  }
}

export const UNOPENABLE_EVENT = 'idp.host/attachments.unopenable';
const ATTACHMENT_REF = /^attachment:([1-9][0-9]?)$/;

/** a file name as one line of plain text: control characters and line breaks become spaces, and a long one is cut */
const oneLine = (s: string): string => { const t = s.replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]+/g, ' ').trim(); return t.length > 120 ? t.slice(0, 120) + '…' : t; };

/** the numbers of the event's attachment:N refs, as idp-host numbers them: only strings of that form, once each, ascending, at most 10; nothing else of the event is read */
export function hostRefs(refs: unknown): number[] {
  if (!Array.isArray(refs)) return [];
  return [...new Set(refs.flatMap((r) => { const m = typeof r === 'string' ? ATTACHMENT_REF.exec(r) : null; return m ? [Number(m[1])] : []; }))].sort((a, b) => a - b).slice(0, 10);
}

/** idp-host's attachment:N is the Nth file it kept (it leaves out the ones it withheld); the position of that file as the page sent it. An N that is none of the
 * kept files is a position past the end of the files sent (the Workspace stores it the same way, so a reload says the same). Without a record of the files
 * (a run this page knows nothing of) N is taken as it is. */
export function sentPosition(files: SentFile[] | undefined, n: number): number {
  if (!files || files.length === 0) return n;
  const kept: number[] = [];
  files.forEach((f, i) => { if (!f.withheld) kept.push(i + 1); });
  return kept[n - 1] ?? files.length + (n - kept.length);
}

/** the notice for the attachments the assistant could not open, from their positions as sent (1-based). Each is the file at that position of what this run was sent,
 * or "附件 N" when the page does not know it. Names are the member's own text and are never markup: the block holds a string that React renders as text.
 * Without any there is no notice, and a second call adds none. */
export function unopenableNotice(turn: AssistantTurn, positions: number[]): AssistantTurn {
  if (turn.blocks.some((b) => b.kind === 'notice' && b.id === UNOPENABLE_EVENT)) return turn;
  const ok = (ns: number[]) => [...new Set(ns.filter((n) => Number.isInteger(n) && n >= 1 && n <= 99))].sort((a, b) => a - b).slice(0, 10);
  const ns = ok(positions);
  const names = ns.map((n) => { const name = oneLine(turn.attachments?.[n - 1]?.name ?? ''); return name || `附件 ${n}`; });
  if (!names.length) return turn;
  const text = `这个助手打不开下面这些附件：${names.join('、')}。可以换一个能处理文件的助手再试。`;
  return { ...turn, blocks: [{ kind: 'notice', level: 'info', text, id: UNOPENABLE_EVENT }, ...turn.blocks] };
}

/** the files of a run's record (D41), by position: a position the record does not have is left with an empty name; only what has the shape is kept */
export function attachmentsOf(run: HostRun | undefined): SentFile[] | undefined {
  if (!run || !Array.isArray(run.attachments)) return undefined;
  const out: SentFile[] = [];
  for (const a of run.attachments as unknown[]) {
    if (typeof a !== 'object' || a === null) continue;
    const { position, name, withheld } = a as { position?: unknown; name?: unknown; withheld?: unknown };
    if (typeof position !== 'number' || !Number.isInteger(position) || position < 1 || position > 10) continue;
    out[position - 1] = { name: typeof name === 'string' ? name : '', ...(withheld === true ? { withheld: true } : {}) };
  }
  for (let i = 0; i < out.length; i++) out[i] ??= { name: '' };
  return out.length ? out : undefined;
}

/** the positions (as sent) the run's record lists as unopenable */
export const unopenableOf = (run: HostRun | undefined): number[] => (run && Array.isArray(run.unopenable) ? (run.unopenable as unknown[]).filter((n): n is number => typeof n === 'number') : []);

const MAX_LIST = 100;
const isN = (n: unknown): n is number => typeof n === 'number' && Number.isInteger(n) && n >= 1 && n <= 999999;
const optStr = (v: unknown): string | undefined => (typeof v === 'string' ? v : undefined);
const numbers = (v: unknown): number[] => (Array.isArray(v) ? [...new Set(v.filter(isN))].sort((a, b) => a - b).slice(0, MAX_LIST) : []);
const objects = (v: unknown): Record<string, unknown>[] => (Array.isArray(v) ? v.filter((x): x is Record<string, unknown> => typeof x === 'object' && x !== null && !Array.isArray(x)) : []);

/** the lists of a run as the shell keeps them: only what has the shape the components rely on (the host and the relay are not trusted to keep it); null when nothing is left */
/** a source's locator as an optional field: absent for an older run and for one that is not a locator (the source stays, without it) */
const locatorOf = (v: unknown): { locator?: KbLocator } => { const l = readLocator(v); return l ? { locator: l } : {}; };

export function readEvidence(v: { sources?: unknown; knowledgeSources?: unknown; unverified?: unknown; unlisted?: unknown }): RunEvidence | undefined {
  const sources = objects(v.sources).filter((s) => isN(s.n) && typeof s.title === 'string' && typeof s.url === 'string').slice(0, MAX_LIST)
    .map((s): RunSource => ({ n: s.n as number, title: s.title as string, url: s.url as string, fetchedAt: optStr(s.fetchedAt), sha256: optStr(s.sha256), webN: isN(s.webN) ? s.webN : undefined, cited: s.cited === true }));
  const knowledgeSources = objects(v.knowledgeSources).filter((s) => isN(s.n) && typeof s.title === 'string' && typeof s.documentId === 'string').slice(0, MAX_LIST)
    .map((s): KnowledgeSource => ({ n: s.n as number, title: s.title as string, documentId: s.documentId as string, where: optStr(s.where), source: optStr(s.source), cited: s.cited === true, ...locatorOf(s.locator) }));
  const unverified = numbers(v.unverified);
  const unlisted = numbers(v.unlisted);
  if (!sources.length && !knowledgeSources.length && !unverified.length && !unlisted.length) return undefined;
  return { sources, knowledgeSources, unverified, unlisted };
}

/** the same sources without a verdict: idp-host compares an answer with them only when its run completes (D84) */
export function unchecked(e: RunEvidence | undefined): RunEvidence | undefined {
  if (!e?.sources?.length && !e?.knowledgeSources?.length) return undefined;
  return { sources: e.sources?.map((s) => ({ ...s, cited: false })), knowledgeSources: e.knowledgeSources?.map((s) => ({ ...s, cited: false })), provisional: true };
}

/** the evidence of a run's representation; one that has not completed was not checked, whatever its lists say */
export function evidenceOf(run: HostRun): RunEvidence | undefined {
  const e = readEvidence({ sources: run.sources, knowledgeSources: run.knowledgeSources, unverified: run.unverifiedCitations, unlisted: run.unlistedCitations });
  return run.status === 'COMPLETED' ? e : unchecked(e);
}

/** whether the event says that the run was given new numbers (D84): a tool's result, or a context that brought some. idp-host has written them by then */
export function numbersCame(ev: AGUIEvent): boolean {
  if (ev.type !== 'CUSTOM') return ev.type === 'TOOL_CALL_RESULT';
  return (ev.name === 'idp.host/context.resolved' || ev.name === 'idp.host/context.stale') && num((ev.value as { numbered?: unknown } | undefined)?.numbered) > 0;
}

/** adds the files each run delivered (the member's files whose source is run:<runId>) to the turns of those runs */
export function withRunFiles(turns: Turn[], files: { id: string; name: string; size: number; mediaType: string; source: string; createdAt?: string }[]): Turn[] {
  const byRun = new Map<string, typeof files>();
  for (const f of files) {
    if (!f.source.startsWith('run:')) continue;
    const run = f.source.slice(4);
    byRun.set(run, [...(byRun.get(run) ?? []), f]);
  }
  return turns.map((t) => {
    if (t.kind !== 'assistant' || !byRun.has(t.runId)) return t;
    const have = new Set(t.blocks.flatMap((b) => (b.kind === 'file' ? [b.ref] : [])));
    const add = (byRun.get(t.runId) ?? []).slice().sort((a, b) => (a.createdAt ?? '').localeCompare(b.createdAt ?? ''))
      .filter((f) => !have.has(f.id)).map((f): Block => ({ kind: 'file', ref: f.id, name: f.name, size: f.size, mediaType: f.mediaType }));
    return add.length ? { ...t, blocks: [...t.blocks, ...add] } : t;
  });
}

/** the tool calls of the turn that wait for the member */
export function pendingConfirmations(turn: AssistantTurn): ToolStep[] {
  return turn.blocks.flatMap((b) => (b.kind === 'tool' && b.call.state === 'pending' ? [b.call] : []));
}

/** the tool calls of the turn that wait for the member's answer (D126) */
export function openQuestions(turn: AssistantTurn): ToolStep[] {
  return turn.blocks.flatMap((b) => (b.kind === 'tool' && b.call.state === 'asking' ? [b.call] : []));
}

/** the assistant's words of the turn, text blocks joined */
export function assistantText(turn: AssistantTurn): string {
  return turn.blocks.flatMap((b) => (b.kind === 'text' ? [b.text] : [])).join('\n\n').trim();
}

const terminal = (status: string) => status === 'COMPLETED' || status === 'FAILED' || status === 'CANCELED';
export const runStatusOf = (s: string): RunStatus =>
  s === 'COMPLETED' ? 'done' : s === 'FAILED' ? 'failed' : s === 'CANCELED' ? 'canceled' : s === 'AWAITING_INPUT' ? 'awaiting' : s === 'QUEUED' ? 'queued' : 'running';
export const isTerminal = (s: string) => terminal(s);

/** the turns of a thread from idp-host's messages: a user message opens a turn, what follows until the
 * next one is the agent's, what the member said to the run on the way among it (D122); runs (oldest first) give the agent's turns their run id and outcome */
export function turnsFromMessages(messages: HostMessage[], runs: HostRun[] = []): Turn[] {
  const out: Turn[] = [];
  let current: AssistantTurn | null = null;
  let users = 0;
  const runFor = (i: number): HostRun | undefined => runs[i];
  for (const m of messages) {
    const interjected = m.role === 'user' && m.kind === 'interjection';
    if (m.role === 'user' && !interjected) {
      if (current === null && out.length > 0) { // a run without an answer (it failed, or still runs): its turn is empty
        out.push(turnOf(runFor(users - 1), newAssistantTurn(runFor(users - 1)?.runId ?? '', 'done')));
      }
      const sent = attachmentsOf(runFor(users));
      out.push({ kind: 'user', id: m.id, text: m.content ?? '', ...(sent ? { files: sent.map((f) => f.name || '附件') } : {}) });
      users++;
      current = null;
      continue;
    }
    // an activity message is structured output, not words: its content is never shown. A surface's is the model's component graph, without the
    // data: it stands for the run whose events hold the snapshot (D47), which must be one of this thread's
    const run = m.kind === 'activity' && m.activityType === SURFACE ? runs.find((r) => m.id === `act_${r.runId}`) : undefined;
    if (m.role === 'system' || (m.kind === 'activity' && !run)) continue;
    if (current === null) {
      current = newAssistantTurn(runFor(users - 1)?.runId ?? '', 'done');
      out.push(current);
    }
    let next: AssistantTurn = current;
    if (interjected) {
      next = { ...next, blocks: [...next.blocks, { kind: 'said', id: m.id, text: m.content ?? '' }] };
    } else if (run) {
      next = withSurface(next, { kind: 'surface', runId: run.runId, restore: 'older', ...(run.finishedAt ? { asOf: run.finishedAt } : {}) });
    } else if (m.role === 'assistant') {
      if (m.content) next = withText(next, m.id, (b) => ({ ...b, text: m.content ?? '', done: true }), true);
      for (const c of m.toolCalls ?? []) next = withTool(next, c.id, c.function.name, (s) => ({ ...s, args: c.function.arguments ?? '', argsDone: true }));
      if (m.error) next = { ...next, blocks: [...next.blocks, { kind: 'notice', level: 'warn', text: m.error }] };
    } else if (m.role === 'tool') {
      next = withTool(next, m.toolCallId ?? '', m.name ?? '', (s) => ({ ...s, result: m.content ?? '', argsDone: true, state: s.state === 'running' ? 'done' : s.state,
        ...(m.error && s.tool === ASK ? { state: 'denied', reason: m.error } : {}) })); // idp-host refused the question: it was never asked (D126)
    }
    out[out.length - 1] = next;
    current = next;
  }
  if (current === null && out.length > 0 && users > 0) out.push(turnOf(runFor(users - 1), newAssistantTurn(runFor(users - 1)?.runId ?? '', 'done')));
  // the outcome of each run, by order
  let i = 0;
  return out.map((t) => (t.kind === 'assistant' ? turnOf(runFor(i++), t) : t));
}

/** what the run's record says it did not get, only what has the shape; idp-host takes twenty messages of a run */
const undeliveredOf = (run: HostRun): Said[] => objects(run.undeliveredMessages).slice(0, MAX_LIST)
  .flatMap((m) => (typeof m.messageId === 'string' && typeof m.content === 'string' ? [{ id: m.messageId, text: m.content }] : []));

function turnOf(run: HostRun | undefined, turn: AssistantTurn): AssistantTurn {
  if (!run) return turn;
  const status = runStatusOf(run.status);
  const error = run.failureCode || run.failureMessage ? { code: run.failureCode ?? '', message: run.failureMessage ?? '' } : turn.error;
  const attachments = attachmentsOf(run);
  let t: AssistantTurn = { ...turn, runId: run.runId || turn.runId, status, error, evidence: evidenceOf(run), ...(attachments ? { attachments } : {}) };
  if (terminal(run.status)) t = undeliveredOf(run).reduce(withSaid, settled(t));
  // D41: from the run's record, which survives a reload. A run that failed shows its failure and no surface (D45).
  return unopenableNotice(status === 'failed' || status === 'canceled' ? withoutSurface(t) : t, unopenableOf(run));
}
