// Shapes of idp.telos.workspace 1.0.0 the shell uses (api/contracts/schema.json is authoritative).

export interface Entity { type: string; id: string }
export interface Workspace { workspaceId: string; name: string; displayName: string }
export interface Target { kind: 'host.run' | 'eer.decision' | 'webhook'; agent?: string; decision?: 'approve' | 'reject'; url?: string }
export interface ActionContract { name: string; title: string; description?: string; input: Record<string, unknown>; target: Target; roles?: string[]; confirm?: boolean; /** a member may have it run at set times without being there (D132) */ schedulable?: boolean }
export interface Manifest { name: string; version: string; title: string; description?: string; publisher: string; entry?: { url: string }; capabilities: string[]; actions: ActionContract[] }
export interface InstalledApp { installation: { installationId: string; app: string; version: string }; manifest: Manifest; digest: string; origin?: string }
export interface ItemAction { app: string; action: string; label?: string; input?: Record<string, unknown> }
/** a web page a finished run read or found (D29; contract RunSource): title and address are untrusted text from the page */
export interface RunSource { n: number; title: string; url: string; fetchedAt?: string; sha256?: string; webN?: number; cited: boolean }
/** a passage of a document a finished run was given a number for (D32; contract KnowledgeSource); `where` is a place in the document as one display string; no address: opening a document comes with the knowledge page */
export interface KnowledgeSource { n: number; title: string; documentId: string; where?: string; source?: string; cited: boolean; locator?: KbLocator }
/** where in a document a passage is (idp.telos.host 1.14.0 SourceLocator; the same shape as idp-cmi's locator for a read and in the outline); the strings are the document's words, untrusted */
export interface KbLocator { headings?: string[]; page?: number; slide?: number; sheet?: string; range?: string; table?: string }
/** what a run's answer cites, as the conversation keeps it (D34): the lists of the run's representation or of its `run.sources` event.
 * provisional: nobody has compared the answer with them (D84) - the run goes on, or did not end well; it then holds sources only, none of them cited */
export interface RunEvidence { sources?: RunSource[]; knowledgeSources?: KnowledgeSource[]; unverified?: number[]; unlisted?: number[]; provisional?: boolean }
export interface InboxItem {
  itemId: string; workspaceId: string; producer: string; externalRef: string;
  kind: 'approval' | 'task' | 'run' | 'notification'; title: string; summary?: string;
  ref: { system: string; kind: string; id: string; url?: string };
  priority: 'low' | 'normal' | 'high' | 'urgent'; dueAt?: string; actions: ItemAction[]; entities: Entity[];
  status: 'open' | 'resolved' | 'withdrawn'; resolution?: { outcome: string; by: string; at: string; note?: string };
  sources?: RunSource[]; knowledgeSources?: KnowledgeSource[]; unverifiedCitations?: number[]; unlistedCitations?: number[];
  version: number; createdAt: string; updatedAt: string; readAt?: string; archivedAt?: string;
}
export interface WorkContext { workspaceId: string; subject: string; entities: Entity[]; app?: string; thread?: string; itemId?: string; version: number }
export interface Invocation { invocationId: string; app: string; action: string; target?: Target; status: 'succeeded' | 'failed'; result?: Record<string, unknown>; error?: { code: string; message: string } }

export interface Me { subject: string; tenant: string; roles: string[]; memory?: boolean; knowledge?: boolean; connections?: boolean; schedules?: boolean }
export interface Member { subject: string; roles: string[]; addedBy: string; addedAt: string }
export interface Release { name: string; version: string; digest: string; status: 'published' | 'revoked'; manifest: Manifest; publishedBy: string; publishedAt: string; revocation?: { by: string; at: string; reason: string } }
export interface InstallationRow { installationId: string; app: string; version: string; config: Record<string, unknown>; revision: number; releaseStatus: 'published' | 'revoked' }
export interface AuditEvent { id: number; at: string; subject: string; action: string; resourceId: string | null; detail: unknown }
export interface Conversation { threadId: string; app: string; action: string; agent: string; runs: number; firstAt: string; lastAt: string; lastRunId: string }
/** the progress of deleting one conversation (H6, D37; contract ConversationDeletion): deleting while the job works, awaiting_session when it waits for the member's session, done at the end */
export interface ConversationDeletion { threadId: string; status: 'deleting' | 'awaiting_session' | 'done'; requestedAt: string; doneAt?: string }
/** a member's file (D23; contract MemberFile): uploaded, or delivered by a run (source run:<runId>) */
export interface MemberFile { id: string; workspace: string; name: string; mediaType: string; size: number; sha256: string; source: string; sensitivity: string; createdAt: string; expiresAt: string }
export interface MemoryItem { id: string; content: string; createdAt: string; validUntil?: string; source?: string; ref?: string; tags: string[] }

// Connected services (ADR-0001 D30; contract idp.telos.workspace 1.4.0)
export type ConnectionStatus = 'not_required' | 'not_connected' | 'connected' | 'reauthorization_required';
export interface ConnectionAccount { status: ConnectionStatus; reason?: string; scope?: string }
export interface Connection { id: string; title: string; status: ConnectionStatus; reason?: string; scope?: string; reviewer?: ConnectionAccount }
export interface ConnectionResult { connection: string; status: 'connected'; returnPath: string; reviewer?: boolean }

// Scheduled tasks (ADR-0001 D129 to D132; contract idp.telos.workspace 1.11.0). Names and inputs are the member's own words, codes the service's: all of it is text to the page.
/** when a task is due: on days of the week (1 is Monday) or on one day of every month, at one to four times of the day, in a time zone */
export interface ScheduleRule { days?: number[]; monthDay?: number | 'last'; at: string[]; tz: string }
export interface ScheduleFiring {
  firingId: string; scheduleId: string; dueAt: string; origin: 'time' | 'manual'; status: 'due' | 'starting' | 'running' | 'done' | 'skipped' | 'failed'; code?: string;
  /** once the run was started: every firing is a conversation of its own */
  runId?: string; threadId?: string; startedAt?: string; endedAt?: string;
}
export interface Schedule {
  scheduleId: string; workspaceId: string; app: string; action: string; name: string; input: Record<string, unknown>; rule: ScheduleRule;
  status: 'active' | 'paused'; /** absent when the member paused it */ pausedCode?: string; nextDue?: string; failures: number; version: number; createdAt: string; updatedAt: string; last?: ScheduleFiring;
}
/** the member's consent to tasks that run while they are away: its state, never the grant itself */
export interface ScheduleGrant { state: 'none' | 'active' | 'refused' | 'revoking'; grantedAt?: string; expiresAt?: string; /** an administrator has stopped the member's tasks */ held: boolean }
/** what an administrator reads: who, the states, the times and the counts */
export interface ScheduleMember { subject: string; grant: ScheduleGrant['state']; held: boolean; active: number; started: number }
export interface ScheduleOverview {
  scheduleId: string; workspaceId: string; subject: string; app: string; action: string; status: Schedule['status']; pausedCode?: string;
  nextDue?: string; lastDue?: string; lastStatus?: ScheduleFiring['status']; failures: number; started: number; createdAt: string;
}
export interface ScheduleAdminView { members: ScheduleMember[]; schedules: ScheduleOverview[] }

// The knowledge pages (ADR-0001 D35; agreement docs/adr/kb5-api.md). The documents, reports and imports are idp-cmi's objects, passed through
// by the Workspace; every field is untrusted text to the page.
/** a knowledge base the member manages (contract KnowledgeBase, idp.telos.workspace 1.6.0) */
export interface KbBase { name: string; displayName: string; scope: string; source?: string; status: 'active' | 'archived'; canWrite: boolean; canManage: boolean }
export interface KbIngest { state?: 'queued' | 'running' | 'succeeded' | 'truncated' | 'failed' | string; error?: string; notice?: string; attempts?: number }
export interface KbDocument {
  documentId: string; title: string; uri: string; status: string; version?: number; knowledgeBase?: string; docType?: string; owner?: string;
  validFrom?: string; reviewDue?: string; entities?: Entity[]; aliases?: string[]; ingest?: KbIngest;
  /** the document a duplicate is a copy of; for an alias that is orphaned (status orphaned) `reason` says why: withdrawn, expired, erased, failed or replaced */
  duplicateOf?: { documentId?: string; uri?: string; reason?: string };
  original?: { mediaType: string; byteSize: number; sha256: string };
}
export interface KbDuplicate { documentId: string; uri: string }
export interface KbOutlineEntry { locator: KbLocator; label: string; chunkCount: number }
export interface KbPassage { text: string; ref?: string }
export interface KbReport {
  reportId: string; documentId: string; uri: string; title: string; where?: string; text: string; reportedBy: string; reportedAt: string;
  status: 'open' | 'resolved' | string; resolvedBy?: string; resolvedAt?: string; note?: string;
}
export interface KbImportEntry { path: string; uri?: string; documentId?: string; duplicateOf?: KbDuplicate; error?: string }
export interface KbImport { status: 'running' | 'done' | 'failed' | string; entries: KbImportEntry[]; counts?: Record<string, number>; /** the cursor of the next page of entries, when there is one */ next?: string; timedOut?: boolean }
