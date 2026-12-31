-- idp-workspace schema v12 (ADR-0001 D129 to D132): agents that start on their own at the times a member set.
--
-- The names and the words of a schedule are in jsonb columns, never in text columns: the verification of an erasure compares every text column with the
-- erased subject, and another member's schedule that happens to be called like them would keep the erasure from ever ending.

-- One row per member who has used schedules: their offline grant (at most one), whether an administrator holds them, and the lock under which their
-- schedules are counted, made and resumed.
--   token_subject: the token's sub (the subject here is its preferred_username); a refreshed token must name both.
--   sealed_token:  the refresh token, AES-GCM under the grant key, bound to tenant, purpose and subject; there exactly while the grant is active.
--   sid:           the identity provider's session of the grant. A grant of the same session replaces the old one; one of another session leaves the old
--                  one to be revoked.
--   revoke:        what still has to be revoked at the identity provider: [{"sid", "sealed"}]. An entry goes when the revocation endpoint has taken it.
--   refresh_lease: the random mark of the one refresh that is under way; what it brings is only written under its mark.
CREATE TABLE schedule_members (
  tenant_id       uuid NOT NULL REFERENCES tenants(id),
  subject         text NOT NULL CHECK (length(subject) BETWEEN 1 AND 256),
  state           text NOT NULL DEFAULT 'none' CHECK (state IN ('none', 'active', 'refused', 'revoking')),
  refused_code    text CHECK (refused_code ~ '^[a-z_]{1,64}$'),
  grant_id        uuid,
  token_subject   text CHECK (length(token_subject) BETWEEN 1 AND 256),
  sealed_token    bytea,
  sid             text CHECK (length(sid) <= 256),
  granted_at      timestamptz,
  expires_at      timestamptz,
  refreshed_at    timestamptz,
  reminded_at     timestamptz,
  refresh_lease   uuid,
  refresh_until   timestamptz,
  revoke          jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(revoke) = 'array'),
  revoke_attempts integer NOT NULL DEFAULT 0,
  revoke_after    timestamptz,
  held            boolean NOT NULL DEFAULT false,
  created_at      timestamptz NOT NULL,
  updated_at      timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, subject),
  CHECK ((state = 'active') = (sealed_token IS NOT NULL)),
  CHECK (state <> 'active' OR (grant_id IS NOT NULL AND token_subject IS NOT NULL AND granted_at IS NOT NULL AND expires_at IS NOT NULL AND refreshed_at IS NOT NULL)),
  CHECK (state <> 'revoking' OR jsonb_array_length(revoke) > 0)
);
CREATE INDEX schedule_members_revoke ON schedule_members (tenant_id, revoke_after) WHERE revoke <> '[]';
CREATE INDEX schedule_members_active ON schedule_members (tenant_id, refreshed_at) WHERE state = 'active';

-- A consent a member has started and not finished (as connection_pending, D30): the hash of the state, one use, 10 minutes. The verifier is sealed.
CREATE TABLE schedule_grant_pending (
  tenant_id       uuid NOT NULL REFERENCES tenants(id),
  subject         text NOT NULL CHECK (length(subject) BETWEEN 1 AND 256),
  state_hash      text NOT NULL CHECK (state_hash ~ '^[0-9a-f]{64}$'),
  sealed_verifier bytea NOT NULL,
  created_at      timestamptz NOT NULL,
  expires_at      timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, subject, state_hash)
);
CREATE INDEX schedule_grant_pending_expiry ON schedule_grant_pending (tenant_id, expires_at);

-- What a member asked for. spec: {"name", "input", "rule"}; the input is kept as JSON text inside it, so that it is sent as it was written.
--   paused_code: why it does not run; none when the member paused it.
--   failures:    how many runs in a row have failed.
--   notice:      the first firing of the present streak that did not run or failed: the inbox item of the streak is named after it.
-- idem and request: SHA-256 of the Idempotency-Key it was made with and of that request.
CREATE TABLE schedules (
  id           uuid PRIMARY KEY,
  tenant_id    uuid NOT NULL REFERENCES tenants(id),
  workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  subject      text NOT NULL CHECK (length(subject) BETWEEN 1 AND 256),
  app          text NOT NULL CHECK (length(app) BETWEEN 1 AND 128),
  action       text NOT NULL CHECK (length(action) BETWEEN 1 AND 128),
  spec         jsonb NOT NULL CHECK (jsonb_typeof(spec->'name') = 'string' AND length(spec->>'name') BETWEEN 1 AND 80
               AND jsonb_typeof(spec->'input') = 'string' AND jsonb_typeof(spec->'rule') = 'object'),
  status       text NOT NULL CHECK (status IN ('active', 'paused')),
  paused_code  text CHECK (paused_code ~ '^[a-z_]{1,64}$'),
  next_due     timestamptz,
  failures     integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
  notice       uuid,
  version      integer NOT NULL DEFAULT 1,
  idem         text CHECK (idem ~ '^[0-9a-f]{64}$'),
  request      text CHECK (request ~ '^[0-9a-f]{64}$'),
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL,
  CHECK ((status = 'active') = (next_due IS NOT NULL)),
  CHECK (status = 'paused' OR paused_code IS NULL),
  UNIQUE (tenant_id, subject, idem)
);
CREATE INDEX schedules_due ON schedules (tenant_id, next_due) WHERE status = 'active';
CREATE INDEX schedules_member ON schedules (tenant_id, subject, workspace_id);

-- One time a schedule was due, or was run by hand. It has its own workspace and subject and no foreign key to the schedule: a schedule that is deleted
-- leaves its firings, so deleting and making it again does not set the day's count to zero. Its id gives the run (ws_<id>), the conversation (sch_<id>)
-- and the idempotency keys, all written before the first request to idp-host.
--   call:        {"name", "tz", "app", "appVersion", "action", "target", "inputDigest"}: what was started, written before it is sent.
--   last_event:  the last event of the run's stream that was followed.
--   lease_token: the random mark of the worker that has it; every write of a worker is made under its mark.
CREATE TABLE schedule_firings (
  id           uuid PRIMARY KEY,
  tenant_id    uuid NOT NULL REFERENCES tenants(id),
  workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  subject      text NOT NULL CHECK (length(subject) BETWEEN 1 AND 256),
  schedule_id  uuid NOT NULL,
  due_at       timestamptz NOT NULL,
  origin       text NOT NULL CHECK (origin IN ('time', 'manual')),
  status       text NOT NULL CHECK (status IN ('due', 'starting', 'running', 'done', 'skipped', 'failed')),
  code         text CHECK (code ~ '^[a-z_]{1,64}$'),
  call         jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(call) = 'object'),
  run_id       text NOT NULL CHECK (run_id ~ '^ws_[0-9a-f]{32}$'),
  thread_id    text NOT NULL CHECK (thread_id ~ '^sch_[0-9a-f]{32}$'),
  last_event   bigint NOT NULL DEFAULT 0,
  lease_token  uuid,
  lease_until  timestamptz,
  attempts     integer NOT NULL DEFAULT 0,
  not_before   timestamptz NOT NULL,
  started_at   timestamptz,
  ended_at     timestamptz,
  idem         text CHECK (idem ~ '^[0-9a-f]{64}$'),
  request      text CHECK (request ~ '^[0-9a-f]{64}$'),
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL,
  UNIQUE (schedule_id, due_at),
  UNIQUE (tenant_id, subject, idem),
  CHECK ((status IN ('done', 'skipped', 'failed')) = (ended_at IS NOT NULL)),
  CHECK (ended_at IS NULL OR lease_token IS NULL),
  CHECK (status NOT IN ('running', 'done') OR started_at IS NOT NULL)
);
CREATE INDEX schedule_firings_open ON schedule_firings (tenant_id, not_before) WHERE status IN ('due', 'starting', 'running');
CREATE INDEX schedule_firings_schedule ON schedule_firings (tenant_id, schedule_id, due_at DESC);
CREATE INDEX schedule_firings_started ON schedule_firings (tenant_id, started_at) WHERE started_at IS NOT NULL;
CREATE INDEX schedule_firings_ended ON schedule_firings (tenant_id, ended_at) WHERE ended_at IS NOT NULL;

DO $$ DECLARE t text; BEGIN
  FOREACH t IN ARRAY ARRAY['schedule_members', 'schedule_grant_pending', 'schedules', 'schedule_firings'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (tenant_id = current_tenant()) WITH CHECK (tenant_id = current_tenant())', t);
  END LOOP;
END $$;

GRANT SELECT, INSERT, UPDATE ON schedule_members TO idp_ws_app;
GRANT SELECT, INSERT, DELETE ON schedule_grant_pending TO idp_ws_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON schedules, schedule_firings TO idp_ws_app;

-- the erasure of a subject: from its approval nothing of theirs is started, and at its end nothing of theirs is left
GRANT SELECT, DELETE ON schedule_members, schedule_grant_pending, schedules, schedule_firings TO idp_ws_eraser;
GRANT UPDATE (state, refused_code, sealed_token, sid, refresh_lease, refresh_until, revoke, revoke_attempts, revoke_after, updated_at) ON schedule_members TO idp_ws_eraser;
GRANT UPDATE (status, paused_code, next_due, updated_at) ON schedules TO idp_ws_eraser;
GRANT UPDATE (status, code, lease_token, lease_until, ended_at, updated_at) ON schedule_firings TO idp_ws_eraser;
