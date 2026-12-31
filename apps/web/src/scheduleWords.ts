// What the member and the administrator read about scheduled tasks (ADR-0001 D129 to D132): a rule, a state and why, how a firing ended, and why a call was
// refused. The service answers with fixed codes; the words are chosen here, and a code this page does not know gets a neutral sentence, never itself.
import { ApiError } from './api.ts';
import { lookup } from './classes.ts';
import { friendly } from './errors.ts';
import { isHere, zoneWords } from './scheduleTime.ts';
import type { Schedule, ScheduleFiring, ScheduleRule } from './types.ts';

const DAYS = ['一', '二', '三', '四', '五', '六', '日'];
export const EVERY_DAY = [1, 2, 3, 4, 5, 6, 7];
export const WORKDAYS = [1, 2, 3, 4, 5];
export const dayName = (d: number): string => DAYS[d - 1] ?? '';

/** when a task runs: "每周一、三、五 08:00", "每月最后一天 18:00", with the zone when it is not the browser's */
export function ruleWords(rule: ScheduleRule): string {
  const days = [...new Set(rule.days ?? [])].sort();
  const on = rule.monthDay === 'last' ? '每月最后一天' : rule.monthDay ? `每月 ${rule.monthDay} 日` : days.length === 7 ? '每天' : days.join() === WORKDAYS.join() ? '每周一到周五' : `每周${days.map(dayName).join('、')}`;
  return `${on} ${[...rule.at].sort().join('、')}${isHere(rule.tz) ? '' : `（${zoneWords(rule.tz)}）`}`;
}

/** the state of a member's consent */
export const GRANT_WORD: Record<string, string> = { none: '还没有同意', active: '有效', refused: '已失效', revoking: '正在收回' };
export const GRANT_CLASS: Record<string, string> = { none: 'state', active: 'state done', refused: 'state failed', revoking: 'state running' };

/** the codes of a schedule that waits for a consent: the next one makes it go on by itself */
export const waitsForConsent = (code: string | undefined): boolean => code === 'no_grant' || code === 'grant_refused' || code === 'grant_expired';

/** why a schedule is paused, and what to do about it */
export const PAUSED_WHY: Record<string, string> = {
  no_grant: '还没有你的同意', grant_refused: '身份系统不再接受你的授权', grant_expired: '你的授权已经到期',
  not_member: '你已经不在这个工作空间里', forbidden: '你没有这个动作需要的角色',
  app_gone: '这个应用已经从工作空间卸下', app_revoked: '这个应用的版本已经撤销', not_schedulable: '这个动作不能再定时运行',
  invalid_input: '动作改过了，原来填的内容不再适用', failures: '连续失败了 3 次', erased: '你的资料正在按要求清除',
};
export const PAUSED_DO: Record<string, string> = {
  no_grant: '在上面同意之后，它会自动开始。', grant_refused: '在上面重新同意之后，它会自动恢复。', grant_expired: '在上面重新同意之后，它会自动恢复。',
  not_member: '请联系管理员把你加回来，再点“恢复”。', forbidden: '请联系管理员，有了角色再点“恢复”。',
  app_gone: '等应用装回来再点“恢复”，不需要了就删除它。', app_revoked: '等应用换了新版本再点“恢复”。', not_schedulable: '不需要了就删除它。',
  invalid_input: '点“编辑”重新填写，保存后会恢复。', failures: '先看看上次的对话，改好之后再点“恢复”。', erased: '它不会再运行。',
};
export function pausedWords(s: Pick<Schedule, 'status' | 'pausedCode'>): string {
  if (s.status !== 'paused') return '';
  if (!s.pausedCode) return '你暂停了它。要它继续，点“恢复”。';
  return `${lookup(PAUSED_WHY, s.pausedCode, '它被暂停了')}。${lookup(PAUSED_DO, s.pausedCode, '点“恢复”试试；还不行，请联系管理员。')}`;
}

export const STATUS: Record<string, string> = { due: '等待开始', starting: '正在启动', running: '运行中', done: '已完成', skipped: '没有运行', failed: '失败' };
const FIRING_CLASS: Record<string, string> = { due: 'state running', starting: 'state running', running: 'state running', done: 'state done', skipped: 'state warn', failed: 'state failed' };
/** why a firing ended as it did, besides what pauses a schedule */
export const FIRING_WHY: Record<string, string> = {
  missed: '那时服务不可用，错过了', still_running: '上一次还没有结束', limit: '最近 24 小时的运行次数用完了', busy: '一小时内没有等到空位', held: '管理员停用了定时任务',
  paused: '开始之前任务已经暂停', deleted: '对话已经删除', unavailable: '助手服务连不上', refused: '助手服务没有接受', run_failed: '运行出错', lost: '没能知道它是怎么结束的', cancelled: '你取消了',
  ...PAUSED_WHY,
};
/** a firing goes on until it is one of done, skipped and failed; one that waits for the member's confirmation goes on */
export const goesOn = (f: Pick<ScheduleFiring, 'status'> | undefined): boolean => f?.status === 'due' || f?.status === 'starting' || f?.status === 'running';
/** how a firing stands: a word with its tint, and why */
export function firingState(f: Pick<ScheduleFiring, 'status' | 'code'>): { word: string; tone: string; why: string } {
  if (f.status === 'done' && f.code === 'cancelled') return { word: '已取消', tone: 'state', why: '' };
  return { word: lookup(STATUS, f.status, '状态不明'), tone: lookup(FIRING_CLASS, f.status, 'state'), why: lookup(FIRING_WHY, f.code) };
}
export function firingWords(f: Pick<ScheduleFiring, 'status' | 'code'>): string {
  const { word, why } = firingState(f);
  return why ? `${word}：${why}` : word;
}

/** why a call about scheduled tasks was refused, in the member's words; what: what was tried */
export function scheduleError(e: unknown, what: string): string {
  if (!(e instanceof ApiError)) return `${what}：没有连上服务器，请再试一次`;
  switch (e.code) {
    case 'SCHEDULE_LIMIT': // one code for three limits; the number is the service's
      if (/^your scheduled runs/.test(e.message)) return `${what}：最近 24 小时的运行次数已经用完，请稍后再试`;
      return `${what}：${/paused ones included/.test(e.message) ? '你的任务太多了（连暂停的也算），请先删除一个' : '启用中的任务已经到上限，请先暂停或删除一个'}`;
    case 'SCHEDULES_HELD': return `${what}：管理员停用了你的定时任务，请联系管理员`;
    case 'SCHEDULE_NO_GRANT': return `${what}：还没有你的同意，请先同意并开启`;
    case 'SCHEDULE_RUNNING': return `${what}：它正在运行，或者马上就要运行`;
    case 'SUBJECT_ERASED': return `${what}：你的资料正在按要求清除，不能再用定时任务`;
    case 'NOT_SCHEDULABLE': case 'ACTION_NOT_FOUND': return `${what}：这个动作不能定时运行`;
    case 'APP_NOT_INSTALLED': return `${what}：这个应用已经从工作空间卸下`;
    case 'APP_REVOKED': return `${what}：这个应用的版本已经撤销`;
    case 'FORBIDDEN': return `${what}：你没有需要的角色，或者不是这个工作空间的成员`;
    case 'NOT_FOUND': return `${what}：没有这个任务，它可能已经删除`;
    case 'CONFLICT': return `${what}：它刚刚在别处改过`;
    case 'INVALID': return `${what}：服务没有接受这些设置，请检查名字、日子、时刻和时区`;
    case 'INVALID_INPUT': case 'UNAUTHENTICATED': case 'RATE_LIMITED': return friendly(e, what); // the words every form has for them
    default: return `${what}：${e.status >= 500 ? '服务暂时不可用，请稍后再试' : '没有成功，请稍后再试；还不行，请联系管理员'}`;
  }
}

/** why a consent was not completed; the state and the code it came with are used up, so the way on is always to begin again */
export function consentError(e: unknown): string {
  if (!(e instanceof ApiError)) return '没有连上服务器，不知道这次同意有没有完成。';
  switch (e.code) {
    case 'SCHEDULE_GRANT_STATE_INVALID': return '这次同意不是你发起的，或者已经用过了。';
    case 'SCHEDULE_GRANT_STATE_EXPIRED': return '这次同意已经超时，10 分钟内要完成。';
    case 'SCHEDULE_GRANT_DENIED': return '你在身份系统的页面上没有同意，什么都没有改变。';
    case 'SCHEDULE_GRANT_MISMATCH': return '身份系统那边登录的是另一个账号，这次同意没有保存。请先在那边换成你自己的账号，再来一次。';
    case 'SCHEDULE_GRANT_UNAVAILABLE': return '身份系统没有应答，请稍后再来一次。';
    case 'SUBJECT_ERASED': case 'CONFLICT': return '你的资料正在按要求清除，不能再用定时任务。';
    case 'FORBIDDEN': return '你没有使用定时任务的权限，请联系管理员。';
    case 'UNAUTHENTICATED': return '登录已失效，这次同意还没有完成。';
    default: return e.status >= 500 ? '服务暂时不可用，这次同意没有完成。' : '这次同意没有完成。';
  }
}
