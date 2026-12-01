-- A thread a Workflow Builder step saved, and which step: Home and Activity
-- say so instead of showing the built-in workflow's pending File and Delete.
CREATE TABLE step_saves (workspace TEXT NOT NULL, channel TEXT NOT NULL, root TEXT NOT NULL, step TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY(workspace, channel, root));
