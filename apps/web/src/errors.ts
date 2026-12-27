import { ApiError } from './api.ts';

// What the member reads when a call fails: the cause in their terms, never a downstream address. The
// codes are the workspace's (ADR-0001 D4: INVALID_INPUT, TARGET_REJECTED, TARGET_UNAVAILABLE) and the
// relayed ones of idp-host (D22).

/** a conversation (or run) the member deleted: idp-host and the workspace answer 410 GONE for its id for good */
export function isGone(e: unknown): boolean { return e instanceof ApiError && (e.status === 410 || e.code === 'GONE'); }

// What an address is (ADR-0001 D80): the rule of internal/workspace/address.go, whose comments say why; the tests of both read the same file of cases.
const ADDRESSES = [/[A-Za-z][A-Za-z0-9+.-]{0,30}:\/\/[!#-&(*-=?-_a-~]+/g, /\[[0-9A-Fa-f.]*:[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*(?:%[0-9A-Za-z._-]+)?\]:[0-9]{1,5}\b/g, /\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}:[0-9]{1,5}\b/g];
const isHost = (s: string) => /[A-Za-z]/.test(s) && /[.-]/.test(s) && !s.includes('_') && !/^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}$/.test(s);

/** the text without its addresses; everything else stays, white space too: for what an app is given */
export const withoutAddresses = (s: string): string => ADDRESSES.reduce((t, a) => t.replace(a, '目标系统'), s)
  .replace(/[A-Za-z0-9_.-]{1,255}:[0-9]{2,5}\b/g, (m) => (isHost(m.slice(0, m.lastIndexOf(':'))) ? '目标系统' : m));

/** the same on one line: for what the page says */
const noAddress = (s: string) => withoutAddresses(s).replace(/\s+/g, ' ').trim();

export function friendly(e: unknown, what = ''): string {
  const prefix = what ? `${what}：` : '';
  if (!(e instanceof ApiError)) return prefix + noAddress(String(e instanceof Error ? e.message : e));
  const m = e.message;
  switch (e.code) {
    case 'TARGET_REJECTED':
      // D81: idp-host has one code for too many runs at once and for the day's allowance; a bare 429 may be an app's backend's
      if (/\bQUOTA_EXCEEDED\b/.test(m)) return `${prefix}现在任务太多，或今天的用量已经用完，请稍后再试`;
      if (/403|FORBIDDEN|DELEGATION_REFUSED/.test(m)) return `${prefix}目标系统拒绝了你：你没有运行这个智能体的权限（需要 host-user 角色），请联系管理员`;
      if (m.includes('a run is still in progress on this thread')) return `${prefix}这条对话里上一次运行还没有结束，请等它结束或先停止它`; // D90
      if (/409|CONFLICT/.test(m)) return `${prefix}目标系统因当前状态拒绝：这条对话可能属于另一个智能体（开一个新对话），或该智能体还没有已发布的版本`;
      if (/404|NOT_FOUND/.test(m)) return `${prefix}目标系统里没有这个智能体`;
      return `${prefix}目标系统拒绝了这次调用（${noAddress(m)}）`;
    case 'TARGET_UNAVAILABLE':
      return `${prefix}目标系统暂时不可用，请稍后再试`;
    case 'INVALID_INPUT':
      return `${prefix}输入不符合要求：${noAddress(m)}`;
    case 'INVALID':
      return `${prefix}请求无效：${noAddress(m)}`;
    case 'GONE':
      return `${prefix}这个会话已删除`;
    case 'NOT_FOUND':
      return `${prefix}找不到对象，它可能已被删除或不属于你`;
    case 'FORBIDDEN':
      return `${prefix}你没有权限执行这个操作`;
    case 'TOO_LARGE':
      return `${prefix}文件太大：${noAddress(m)}`;
    case 'QUOTA': // the files of a member; they expire by themselves
      return `${prefix}你的文件已到配额上限，请等旧文件到期后再上传，或联系管理员`;
    case 'UNSUPPORTED_MEDIA':
      return `${prefix}不支持这种文件：${noAddress(m)}`;
    case 'IMPORT_LIMIT':
      return `${prefix}同时进行的导入太多：每人同时最多 3 个，整个租户最多 10 个，排队的压缩包合计最多 1 GiB。等一个导入结束再传。`;
    case 'RATE_LIMITED':
      return `${prefix}请求太频繁，请稍后再试`;
    case 'NOT_CONFIGURED':
      return `${prefix}这个工作区没有配置知识库`;
    case 'CONFLICT':
      return `${prefix}状态已改变：${noAddress(m)}`;
    case 'UNAUTHENTICATED':
      return `${prefix}登录已失效，请重新登录`;
    default:
      return `${prefix}${e.code} ${noAddress(m)}`.trim();
  }
}

/** why a run's events will not come however often they are asked for (D76), in the member's words; '' when the next try may do better */
export function streamRefusal(e: unknown): string {
  if (!(e instanceof ApiError) || e.status < 400 || e.status > 499 || [401, 408, 429].includes(e.status)) return '';
  return friendly(new ApiError(e.status, e.status === 403 ? 'FORBIDDEN' : e.status === 404 ? 'NOT_FOUND' : e.code, e.message));
}

/** what a turn says whose run cannot be followed for now: it has not failed */
export const lostWords = (e: unknown): string => (e instanceof ApiError && e.status === 401 ? '登录已失效，请重新登录' : '和服务器的连接断了，运行可能还在继续。');

/** a run's failure as idp-host names it (RUN_ERROR / failureCode), in the member's words */
export function runFailure(code: string, message: string): string {
  switch (code) {
    case 'RUN_TIMEOUT': return '智能体超过了运行时限';
    case 'CANCELED': return '已取消';
    case 'MODEL_ERROR': return `模型调用失败${message ? '：' + noAddress(message) : ''}`;
    case 'CONTEXT_UNAVAILABLE': return '取不到企业知识，运行被拒绝';
    case 'GUARD_BLOCKED': return '输出被内容护栏拦下';
    case 'surface.fetch_failed': return '这个界面的数据没能取到，请稍后再试';
    case 'surface.source_unusable': return '这个界面的数据来源在这里用不了，请联系管理员';
    default: return [code, noAddress(message)].filter(Boolean).join(' ') || '运行失败';
  }
}

/** why a run did not take what the member said to it (D121): the words stay in the box. An idp-host that does not know the route answers 404 without a code
 * of its own; no answer at all leaves it open whether the words arrived, and the next try carries the same key */
export function notTaken(e: unknown): string {
  if (!(e instanceof ApiError)) return '没有连上服务器，请再按一次；已经送到的不会重复';
  switch (e.code) {
    case 'RUN_ENDED': return '这次运行刚结束，再按一次就作为新消息发出';
    case 'RUN_ENDING': return '这次运行正要结束，等它结束后再发';
    case 'MESSAGE_NOT_TAKEN': return '这个助手运行时不收新消息，请等它结束';
    case 'MESSAGE_LIMIT': return '这次运行里已经插了太多话，请等它结束';
    case 'HTTP_404': return '当前版本还不支持在运行中插话，请等它结束再发';
    case 'INVALID': return '这段话发不出去：最多 16,000 个字符，只能是文字';
    default: return friendly(e, '插话失败');
  }
}

/** why idp-host has not taken the member's answer to a question (D126): what was written stays */
export function notAnswered(e: unknown): string {
  if (!(e instanceof ApiError)) return '没有连上服务器，请再按一次；同一个回答不会算两次';
  if (e.status === 409) return '这个问题已经有了回答，或者已经过期';
  if (e.code === 'INVALID') return '回答不符合要求：每一题最多 1,000 个字符，直接打字最多 4,000 个字符';
  return friendly(e, '回答没有送到');
}

/** why a report did not go, in the member's words: idp-cmi takes twenty reports an hour of a member (RATE_LIMITED), anything else is told as any failure */
export function reportFailure(e: unknown): string {
  if (e instanceof ApiError && e.status === 429 && e.code === 'RATE_LIMITED') return '报错太频繁：每小时最多 20 次，请稍后再试';
  return friendly(e, '报错失败');
}
