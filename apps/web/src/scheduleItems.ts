// The inbox items the service writes about scheduled tasks (ADR-0001 D131), in the member's words. The service writes fixed English sentences
// (internal/workspace/schedules.go, adapters/store/postgres/schedule_grants.go), which scripts read too; this is the one table for them, and
// scheduleItems.test.ts reads the sentences out of those files. One that is not in it is shown as it came. Loaded when the inbox has such an item.
import { lookup } from './classes.ts';
import { splitTitle } from './runItem.ts';
import type { InboxItem } from './types.ts';

export const SENTENCES: Record<string, string> = {
  'The consent to run tasks while you are away is not valid any more. Give it again to go on.': '你对定时任务的授权失效了。重新同意之后，任务会自动恢复。',
  'The consent to run tasks while you are away has ended. Give it again to go on.': '你对定时任务的授权已经到期。重新同意之后，任务会自动恢复。',
  'There is no consent to run tasks while you are away. Give it to go on.': '还没有你对定时任务的同意。同意之后，任务才会运行。',
  'The schedule is paused: you are not a member of this workspace any more.': '任务暂停了：你已经不在这个工作空间里。',
  'The schedule is paused: you do not have the role this action needs.': '任务暂停了：你没有这个动作需要的角色。',
  'The schedule is paused: the app is not installed in this workspace any more.': '任务暂停了：这个应用已经从工作空间卸下。',
  "The schedule is paused: the app's release was revoked.": '任务暂停了：这个应用的版本已经撤销。',
  'The schedule is paused: this action does not run on a schedule any more.': '任务暂停了：这个动作不能再定时运行。',
  'The schedule is paused: the action has changed and does not take what was set. Set it again.': '任务暂停了：动作改过，原来填的内容不再适用。请重新填写。',
  'The schedule is paused: it failed three times in a row.': '任务暂停了：它连续失败了 3 次。',
  'It did not run: the service was not available at that time.': '没有运行：那时服务不可用。',
  'It did not run: the run before it had not ended.': '没有运行：上一次还没有结束。',
  'It did not run: the scheduled runs of the last 24 hours are used up.': '没有运行：最近 24 小时的运行次数用完了。',
  'It did not run: there was no free place within an hour.': '没有运行：一小时内没有等到空位。',
  'It did not run: an administrator has stopped your scheduled tasks.': '没有运行：管理员停用了你的定时任务。',
  'It did not run: the assistant service could not be reached within an hour.': '没有运行：一小时内没有连上助手服务。',
  'It did not run: the assistant service refused it.': '没有运行：助手服务没有接受。',
};
const TITLES: Record<string, string> = { 'Scheduled tasks are paused': '定时任务已暂停', 'The consent for scheduled tasks ends soon': '定时任务的授权快到期了' };
const ENDS = /^Your consent to run tasks while you are away ends on (\d{4})-(\d\d)-(\d\d)\. Give it again to keep them running\.$/;
/** how the service closes its own items */
const OUTCOMES: Record<string, string> = { superseded: '有了更新的结果', succeeded: '之后运行成功了', renewed: '已重新同意', stopped: '你停止了授权', deleted: '任务已删除', expired: '授权已到期' };

export interface ItemWords { title: string; text: string; outcome?: string }

/** the words of an item this service wrote (runItem.ts: ofSchedule) */
export function itemWords(item: Pick<InboxItem, 'title' | 'summary' | 'resolution'>): ItemWords {
  const text = item.summary ?? '', ends = ENDS.exec(text);
  return {
    title: lookup(TITLES, item.title, splitTitle(item.title).base),
    text: ends ? `你对定时任务的授权到 ${Number(ends[1])}年${Number(ends[2])}月${Number(ends[3])}日（UTC）为止。重新同意，任务就不会中断。` : lookup(SENTENCES, text, text),
    outcome: item.resolution && lookup(OUTCOMES, item.resolution.outcome, item.resolution.outcome),
  };
}
