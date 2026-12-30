-- 000075: the board admission controller's round-robin cursor (design
-- 0082 §4.3/§4.4.3, story S3; the `hierarchical` policy).
--
-- One row per tree node (owner, workspace, project): when the node last
-- had a story admitted. When the floors oversubscribe (more children with
-- ready work than seats), a freed seat goes to the eligible child with
-- the oldest stamp (never admitted first, ties by id). Upserted inside the
-- admission transaction under the owner advisory lock. Losing it degrades
-- to id order, never to a wrong decision. node_id is text: owner user ids
-- and workspace/project uuids share the column.

CREATE TABLE IF NOT EXISTS public.board_admission_last (
  node_kind        text        NOT NULL CHECK (node_kind IN ('owner','workspace','project')),
  node_id          text        NOT NULL,
  last_admitted_at timestamptz NOT NULL,
  PRIMARY KEY (node_kind, node_id)
);
