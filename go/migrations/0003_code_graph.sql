-- Code graph edges used for automatic context profiling.
-- Nodes are artifact refs (repo://...); edges may exist before the artifact is
-- registered, so refs are not foreign keys. Built-in indexer writes imports,
-- test_of and co_change; external LSP/SCIP/tree-sitter tools may upsert
-- symbol/reference/related edges via the control API.

CREATE TABLE code_edges (
  workspace_id text NOT NULL,
  from_ref text NOT NULL,
  to_ref text NOT NULL,
  kind text NOT NULL CHECK (kind IN ('imports', 'test_of', 'co_change', 'symbol', 'reference', 'related')),
  weight numeric NOT NULL DEFAULT 1 CHECK (weight > 0),
  confidence numeric NOT NULL DEFAULT 1 CHECK (confidence >= 0 AND confidence <= 1),
  evidence jsonb NOT NULL DEFAULT '{}'::jsonb,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, from_ref, to_ref, kind)
);

CREATE INDEX code_edges_from_idx ON code_edges (workspace_id, from_ref);
CREATE INDEX code_edges_to_idx ON code_edges (workspace_id, to_ref);
CREATE INDEX code_edges_kind_idx ON code_edges (workspace_id, kind);
