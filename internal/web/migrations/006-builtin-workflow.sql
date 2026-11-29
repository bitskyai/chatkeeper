CREATE TABLE builtin_workflow_runs (workspace TEXT NOT NULL, channel TEXT NOT NULL, root TEXT NOT NULL, state TEXT NOT NULL, due INTEGER NOT NULL DEFAULT 0, created INTEGER NOT NULL, updated INTEGER NOT NULL, PRIMARY KEY(workspace, channel, root));
CREATE INDEX builtin_workflow_runs_due ON builtin_workflow_runs(due) WHERE due > 0;
CREATE TABLE builtin_workflow_steps (workspace TEXT NOT NULL, step TEXT NOT NULL, enabled_at INTEGER NOT NULL, PRIMARY KEY(workspace, step));
