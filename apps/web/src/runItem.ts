import { runFailure } from './errors.ts';
import type { InboxItem } from './types.ts';

// What the member reads on the item of an agent run (ADR-0001 D68). The run follower (internal/runs) ends the item's title with the run's state and
// writes the summary in fixed English forms, which scripts and a framed app read too; here they become the member's words. The forms are those of
// internal/runs/testdata/run_items.json, which the tests of both sides read. A form that is not known is shown as it came.

// what a run's producer appends to the item's title as the run goes on (internal/runs, D11 / D18)
const runStates: [string, string, string][] = [
  [' — running', '运行中', 'running'], [' — awaiting confirmation', '等待确认', 'awaiting'], [' — waiting for input', '等待输入', 'awaiting'],
  [' — finished', '已完成', 'done'], [' — failed', '失败', 'failed'], [' — result unavailable', '结果不可用', 'failed'],
  [' — not run', '没有运行', 'warn'], [' — paused', '已暂停', 'warn'], // a scheduled task's (internal/workspace/schedules.go, D131)
];
const FILES = 'Files delivered: ';
const STARTED = /^The agent run \S+ has started\.$/;
// the second form of the first sentence is that of items written before the conversation could take the decision
const AWAITING = /^The agent wants to call (.+) and waits for the run owner's confirmation(?: in the conversation\.|\. It cannot be confirmed in the Workspace yet\.)(?: The request expires at [\d :-]+ UTC; an expired request counts as rejected\.)?$/s;
// D128
const ASKING = /^The agent asks (\d+) questions? and waits for the run owner's answer in the conversation\./;

/** a run item's title split from the state its producer appended */
export function splitTitle(title: string): { base: string; state?: string; tone?: string } {
  for (const [suffix, label, tone] of runStates) if (title.endsWith(suffix)) return { base: title.slice(0, -suffix.length), state: label, tone };
  return { base: title };
}

/** what an item of the scheduled tasks is about (D131): one of them, or the member's consent; its words are in scheduleItems.ts */
export function ofSchedule(item: Pick<InboxItem, 'producer' | 'ref'>): 'schedule' | 'schedule-grant' | undefined {
  const { kind } = item.ref;
  return item.producer === 'idp-workspace' && (kind === 'schedule' || kind === 'schedule-grant') ? kind : undefined;
}

export interface RunWords {
  /** the names of the files the run delivered, as one text: a name may hold a comma */
  files?: string;
  /** plain words */
  text?: string;
  /** the agent's answer: Markdown */
  answer?: string;
}

/** the words of an item the follower wrote; undefined for any other item, and for one without a state */
export function runWords(item: Pick<InboxItem, 'producer' | 'ref' | 'title' | 'summary'>): RunWords | undefined {
  const { state } = splitTitle(item.title);
  if (item.producer !== 'idp-workspace' || item.ref.system !== 'host' || item.ref.kind !== 'run' || !state) return undefined;
  let rest = item.summary ?? '';
  let files: string | undefined;
  if (rest.startsWith(FILES)) {
    const end = rest.indexOf('\n\n');
    files = rest.slice(FILES.length, end < 0 ? undefined : end);
    rest = end < 0 ? '' : rest.slice(end + 2);
  }
  switch (state) {
    case '运行中': return { files, text: STARTED.test(rest) ? '' : rest };
    case '等待确认': {
      const tool = AWAITING.exec(rest)?.[1];
      return { files, text: tool ? `智能体要调用 ${tool === 'a tool' ? '一个工具' : tool}，等你确认。在对话中打开后可以允许或拒绝。` : rest };
    }
    case '等待输入': {
      const questions = ASKING.exec(rest)?.[1];
      return { files, text: questions ? `智能体问了你 ${questions} 个问题，等你回答。在对话中打开后可以回答。` : '这次运行在等一个这里给不了的输入。' };
    }
    case '已完成': return rest === 'The run finished without a text answer.' ? { files, text: '运行结束，没有文字回答。' } : { files, answer: rest };
    case '失败': {
      const [, code, message] = /^([\w.-]*)(?: (.*))?$/s.exec(rest) ?? ['', '', rest]; // a failure without a code is all message
      return { files, text: runFailure(code, message ?? '') };
    }
    default: return { files, text: '没能跟上这次运行，结果请在对话中打开查看。' };
  }
}

/** the line about the files, for the page and for the search */
export const deliveredLine = (words: RunWords | undefined): string => (words?.files ? `交付了文件：${words.files}` : '');
