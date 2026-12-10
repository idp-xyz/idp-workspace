-- idp-workspace schema v10 (ADR-0001 D41): what the Workspace sent with each run. One row per attached file, written in the transaction
-- that records the invocation which started the run: the position is the file's place in the run's attachment list as the Workspace sent
-- it (1-based, the order of idp.host/attachments), with the name and type the member's file had then. It lets a conversation that is
-- opened again show the files of its past questions, and the notice of the attachments the assistant could not open
-- (idp.host/attachments.unopenable, which names positions only). No file content, no ticket.
--   withheld: idp-host held the file back (idp.host/attachment.withheld); idp-host numbers attachment:N over the files it kept, so the
--             follower needs this to turn its numbers into positions as sent.
--   unopenable: the assistant could not open the file (set by the follower from the host's event, as a position as sent).
-- file_id is not a foreign key: the file may expire or be deleted while the run's record of what was sent stays until the conversation is.
-- The app role writes and reads; it may only update the two marks. Only the eraser role deletes (a deleted conversation, an erased subject).
CREATE TABLE run_files (
  tenant_id    uuid NOT NULL REFERENCES tenants(id),
  workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  run          text NOT NULL CHECK (length(run) BETWEEN 1 AND 160),
  position     smallint NOT NULL CHECK (position BETWEEN 1 AND 10),
  subject      text NOT NULL CHECK (length(subject) BETWEEN 1 AND 256),
  file_id      uuid NOT NULL,
  name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  media_type   text NOT NULL CHECK (length(media_type) BETWEEN 3 AND 255),
  withheld     boolean NOT NULL DEFAULT false,
  unopenable   boolean NOT NULL DEFAULT false,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, run, position)
);
CREATE INDEX run_files_subject ON run_files (tenant_id, subject);
ALTER TABLE run_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE run_files FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON run_files USING (tenant_id = current_tenant()) WITH CHECK (tenant_id = current_tenant());
GRANT SELECT, INSERT ON run_files TO idp_ws_app;
GRANT UPDATE (withheld, unopenable) ON run_files TO idp_ws_app;
GRANT SELECT, DELETE ON run_files TO idp_ws_eraser;
