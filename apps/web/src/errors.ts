import { ApiError } from './api.ts';

// What the member reads when a call fails: the cause in their terms, never a downstream address. The
// codes are the workspace's (ADR-0001 D4: INVALID_INPUT, TARGET_REJECTED, TARGET_UNAVAILABLE) and the
// relayed ones of idp-host (D22).

/** a conversation (or run) the member deleted: idp-host and the workspace answer 410 GONE for its id for good */
export function isGone(e: unknown): boolean { return e instanceof ApiError && (e.status === 410 || e.code === 'GONE'); }

const noAddress = (s: string) => s.replace(/https?:\/\/[^\s)]+/g, '目标系统').replace(/\s+/g, ' ').trim();

export function friendly(e: unknown, what = ''): string {
  const prefix = what ? `${what}：` : '';
  if (!(e instanceof ApiError)) return prefix + noAddress(String(e instanceof Error ? e.message : e));
  const m = e.message;
  switch (e.code) {
    case 'TARGET_REJECTED':
      if (/403|FORBIDDEN|DELEGATION_REFUSED/.test(m)) return `${prefix}目标系统拒绝了你：你没有运行这个智能体的权限（需要 host-user 角色），请联系管理员`;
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

/** why a report did not go, in the member's words: idp-cmi takes twenty reports an hour of a member (RATE_LIMITED), anything else is told as any failure */
export function reportFailure(e: unknown): string {
  if (e instanceof ApiError && e.status === 429 && e.code === 'RATE_LIMITED') return '报错太频繁：每小时最多 20 次，请稍后再试';
  return friendly(e, '报错失败');
}
