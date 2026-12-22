import { describe, expect, it } from 'vitest';
import { ApiError } from '../src/api.ts';
import { friendly, reportFailure, runFailure } from '../src/errors.ts';

describe('friendly', () => {
  it('says what happened in the member\'s terms and never repeats a downstream address', () => {
    const refused = friendly(new ApiError(409, 'TARGET_REJECTED', 'http://idp-host.idp-host.svc.cluster.local:8450 answered 403 FORBIDDEN'), '问订单助手');
    expect(refused).toContain('问订单助手：');
    expect(refused).toContain('host-user');
    expect(refused).not.toContain('svc.cluster.local');
    const conflict = friendly(new ApiError(409, 'TARGET_REJECTED', 'http://idp-host:8450 answered 409 CONFLICT'));
    expect(conflict).toContain('另一个智能体'); // the cause the member can act on, not a guess about releases
    expect(conflict).not.toContain('idp-host:8450');
    expect(friendly(new ApiError(502, 'TARGET_UNAVAILABLE', 'http://x unreachable'))).toBe('目标系统暂时不可用，请稍后再试');
    expect(friendly(new ApiError(422, 'INVALID_INPUT', '/message: minLength'))).toBe('输入不符合要求：/message: minLength');
    expect(friendly(new ApiError(404, 'NOT_FOUND', 'no such run'))).toContain('找不到');
    expect(friendly(new ApiError(418, 'TEAPOT', 'see http://a.b/c'))).toBe('TEAPOT see 目标系统');
    expect(friendly(new Error('boom'))).toBe('boom');
  });
  it('says what the quota of the member\'s files is, without the server\'s words', () => {
    expect(friendly(new ApiError(409, 'QUOTA', 'your files would exceed your quota (200 files, 500 MB); delete some first'), '上传 a.pdf 失败')).toBe('上传 a.pdf 失败：你的文件已到配额上限，请等旧文件到期后再上传，或联系管理员');
  });
  it('says a quota of the target as one: too many tasks, or the day\'s allowance; try later (D81)', () => {
    const quota = '现在任务太多，或今天的用量已经用完，请稍后再试';
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', 'idp-host answered 429 QUOTA_EXCEEDED'), '问订单助手 失败')).toBe(`问订单助手 失败：${quota}`);
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', 'http://idp-host:8450 answered 429 QUOTA_EXCEEDED'))).toBe(quota); // recorded before
    // an app's backend may answer 429 for reasons of its own
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', 'webhook answered HTTP 429'))).toBe('目标系统拒绝了这次调用（webhook answered HTTP 429）');
    expect(friendly(new ApiError(429, 'QUOTA_EXCEEDED', 'x'))).not.toBe(quota); // only of a target
  });
  it('knows a refusal by its status and code, whatever the target is called (D80)', () => {
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', 'idp-host answered 403 FORBIDDEN'))).toContain('host-user');
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', 'idp-host answered 409 CONFLICT'))).toContain('另一个智能体');
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', 'idp-host answered 404 NOT_FOUND'))).toBe('目标系统里没有这个智能体');
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', 'idp-eer answered 422 HTTP_422'))).toBe('目标系统拒绝了这次调用（idp-eer answered 422 HTTP_422）');
  });
  it('tells a conversation whose run goes on from one of another agent (D90)', () => {
    const goesOn = 'idp-host answered 409 CONFLICT: a run is still in progress on this thread';
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', goesOn), '问订单助手 失败')).toBe('问订单助手 失败：这条对话里上一次运行还没有结束，请等它结束或先停止它');
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', 'idp-host answered 409 CONFLICT'))).toBe('目标系统因当前状态拒绝：这条对话可能属于另一个智能体（开一个新对话），或该智能体还没有已发布的版本');
    expect(friendly(new ApiError(409, 'TARGET_REJECTED', 'idp-eer answered 409 approval_state_conflict'))).toContain('目标系统因当前状态拒绝');
  });
  it('names a run\'s end', () => {
    expect(runFailure('RUN_TIMEOUT', '')).toBe('智能体超过了运行时限');
    expect(runFailure('CANCELED', 'canceled by the owner')).toBe('已取消');
    expect(runFailure('MODEL_ERROR', 'upstream 500 at http://m/v1')).toBe('模型调用失败：upstream 500 at 目标系统');
    expect(runFailure('', '')).toBe('运行失败');
  });
});

describe('the limits of the knowledge routes (idp-cmi kb5)', () => {
  it('says what IMPORT_LIMIT is: three imports of a requester, ten of a tenant, 1 GiB of staged zips, and that waiting for one to end is the cure', () => {
    const m = friendly(new ApiError(429, 'IMPORT_LIMIT', 'too many imports'), '导入失败');
    expect(m).toMatch(/3 个/);
    expect(m).toMatch(/10 个/);
    expect(m).toMatch(/1 GiB/);
    expect(m).toMatch(/等/);
    expect(m).not.toContain('too many imports');
  });

  it('says a report rate limit as one: twenty an hour', () => {
    const m = reportFailure(new ApiError(429, 'RATE_LIMITED', 'slow down'));
    expect(m).toMatch(/每小时/);
    expect(m).toMatch(/20/);
    expect(reportFailure(new ApiError(404, 'NOT_FOUND', 'x'))).toMatch(/报错失败/);
    expect(reportFailure(new Error('down'))).toMatch(/报错失败/);
  });
});
