-- idp-workspace schema v9 (ADR-0001 D37, platform H6): deleting a conversation and erasing a subject.
--
-- The service role idp_ws_app still cannot delete (and cannot update an invocation or an audit row). Everything that removes or
-- scrubs a member's content runs under the dedicated role idp_ws_eraser, which the service connects as through a second pool
-- (IDP_ERASER_DATABASE_URL); the app role only gains SELECT on the three tables below, to hide what is deleted and to answer 410.

DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'idp_ws_eraser') THEN
    CREATE ROLE idp_ws_eraser NOLOGIN NOBYPASSRLS;
  END IF;
END $$;

-- the durable deletion job of one conversation (a member's thread): tombstone the runs, delete at idp-host, clean here. The row
-- stays when it is done: it is the tombstone of the thread (a deleted id answers 410 to the member who owned it, never 404).
-- step: 0 nothing done, 1 the runs are tombstoned, 2 idp-host has deleted the thread, 3 this workspace is cleaned (= done).
-- sealed_token: the member's credential for idp-host (AES-GCM under a key derived from the erasure master key), kept only until
-- step 2 and only when that key is configured; state 'awaiting_session' says the credential was refused or is missing.
CREATE TABLE thread_deletions (
  id           uuid PRIMARY KEY,
  tenant_id    uuid NOT NULL REFERENCES tenants(id),
  workspace_id uuid NOT NULL,
  subject      text NOT NULL CHECK (length(subject) BETWEEN 1 AND 256),
  thread_id    text NOT NULL CHECK (thread_id ~ '^[A-Za-z0-9_.:-]{1,128}$'),
  status       text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'done')),
  step         integer NOT NULL DEFAULT 0 CHECK (step BETWEEN 0 AND 3),
  state        text NOT NULL DEFAULT '' CHECK (state IN ('', 'retrying', 'awaiting_session')),
  attempts     integer NOT NULL DEFAULT 0,
  not_before   timestamptz NOT NULL DEFAULT now(),
  lease_until  timestamptz,
  sealed_token bytea,
  last_error   text NOT NULL DEFAULT '' CHECK (length(last_error) <= 200),
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  done_at      timestamptz,
  UNIQUE (tenant_id, subject, thread_id)
);
CREATE INDEX thread_deletions_due ON thread_deletions (not_before) WHERE status = 'pending';
CREATE INDEX thread_deletions_thread ON thread_deletions (tenant_id, thread_id);

-- the Workspace-side run tombstone: a run named here never gets an inbox item again (PutItem checks it in the item's own
-- transaction). Ids only. kind says which job or erasure wrote it, ref is that job's or erasure's id.
CREATE TABLE run_tombstones (
  tenant_id  uuid NOT NULL REFERENCES tenants(id),
  run        text NOT NULL CHECK (length(run) BETWEEN 1 AND 160),
  thread_id  text,
  kind       text NOT NULL CHECK (kind IN ('deletion', 'erasure')),
  ref        uuid NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, run)
);
CREATE INDEX run_tombstones_thread ON run_tombstones (tenant_id, thread_id) WHERE thread_id IS NOT NULL;
CREATE INDEX run_tombstones_ref ON run_tombstones (tenant_id, ref);

-- the unified erasure API (platform design h6-erasure-design, section 3): the record of the processing is kept. The subject is
-- only an HMAC under the tenant's key (derived from the master key), plus a sealed copy until the erasure is verified.
CREATE TABLE erasures (
  id             uuid PRIMARY KEY,
  tenant_id      uuid NOT NULL REFERENCES tenants(id),
  requested_by   text NOT NULL,
  approved_by    text,
  approved_at    timestamptz,
  status         text NOT NULL CHECK (status IN ('awaiting_approval', 'pending', 'running', 'verified', 'failed')),
  subject_hmac   text NOT NULL,
  subject_sealed bytea,
  reason_sha256  text NOT NULL,
  idem_key       text NOT NULL,
  request_hmac   text NOT NULL,
  domains        jsonb NOT NULL DEFAULT '{}',
  attempts       integer NOT NULL DEFAULT 0,
  not_before     timestamptz NOT NULL DEFAULT now(),
  lease_until    timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  verified_at    timestamptz
);
CREATE UNIQUE INDEX erasures_one_per_subject ON erasures (tenant_id, subject_hmac);
CREATE UNIQUE INDEX erasures_one_per_key ON erasures (tenant_id, requested_by, idem_key);
CREATE INDEX erasures_due ON erasures (not_before) WHERE status IN ('pending', 'running', 'failed');

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['thread_deletions', 'run_tombstones', 'erasures'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (tenant_id = current_tenant()) WITH CHECK (tenant_id = current_tenant())', t);
  END LOOP;
END $$;

-- the app role reads, never writes: what is deleted is hidden and answered with 410 (thread_deletions, run_tombstones), and a
-- member whose erasure is approved can no longer start actions (erasures)
GRANT SELECT ON thread_deletions, run_tombstones, erasures TO idp_ws_app;

-- the eraser role: exactly what the jobs and the purge touch, column by column where it rewrites
GRANT SELECT ON tenants, schema_migrations TO idp_ws_eraser;
GRANT SELECT, INSERT, UPDATE, DELETE ON thread_deletions TO idp_ws_eraser;
GRANT SELECT, INSERT ON run_tombstones TO idp_ws_eraser;
GRANT SELECT, INSERT, UPDATE ON erasures TO idp_ws_eraser;
GRANT SELECT ON action_invocations TO idp_ws_eraser;
GRANT UPDATE (subject, result, error, input_digest, idempotency_key, request_sha256) ON action_invocations TO idp_ws_eraser;
GRANT SELECT, DELETE ON inbox_items, inbox_marks, work_contexts, member_files, file_ticket_uses, connection_pending TO idp_ws_eraser;
GRANT UPDATE (title, summary, sources, unverified_citations, knowledge_sources, unlisted_citations, resolution, assignee_subjects, entities, actions, version, updated_at) ON inbox_items TO idp_ws_eraser;
GRANT SELECT, INSERT ON file_runs_ended TO idp_ws_eraser;
GRANT SELECT, INSERT ON audit_events TO idp_ws_eraser;
GRANT UPDATE (subject, resource_id, detail) ON audit_events TO idp_ws_eraser;
GRANT USAGE ON SEQUENCE audit_events_id_seq TO idp_ws_eraser;
