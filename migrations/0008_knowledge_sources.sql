-- idp-workspace schema v8 (ADR-0001 D32, idp.telos.host 1.13.0): the knowledge sources of a finished run and the
-- citation numbers that are valid in its thread but not in this run's lists, kept on its inbox item beside the web
-- sources of migration 0006. Both are NULL for every item that has none (all items before this migration), so the
-- existing rows, policies and grants are unchanged: whoever may see an item sees these, nobody else.
-- knowledge_sources: [{n, title, documentId, where?, source?, cited}], ordered by n, at most 100 (the follower checks
-- every field before it writes; the checks here are the last line). unlisted_citations: numbers from 1 to 999999.
ALTER TABLE inbox_items
  ADD COLUMN knowledge_sources jsonb CHECK (knowledge_sources IS NULL OR (jsonb_typeof(knowledge_sources) = 'array' AND jsonb_array_length(knowledge_sources) BETWEEN 1 AND 100 AND pg_column_size(knowledge_sources) <= 1048576)),
  ADD COLUMN unlisted_citations integer[] CHECK (unlisted_citations IS NULL OR cardinality(unlisted_citations) BETWEEN 1 AND 100);
