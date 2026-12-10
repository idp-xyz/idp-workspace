-- idp-workspace schema v11 (ADR-0001 D41-9): an attachment:N of idp-host that is none of the files it kept (a record that does not match what the
-- Workspace sent) is stored as a position past the end of the run's files, so that a page that is opened again says "附件 N" for it, as the live page does.
-- It is kept on the run's first row (position 1); a row's own position is never in it. Same grants as the marks it sits with.
ALTER TABLE run_files ADD COLUMN unopenable_extra smallint[] NOT NULL DEFAULT '{}' CHECK (cardinality(unopenable_extra) <= 10);
GRANT UPDATE (unopenable_extra) ON run_files TO idp_ws_app;
