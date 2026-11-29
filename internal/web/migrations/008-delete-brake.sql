CREATE TABLE delete_epochs (workspace TEXT PRIMARY KEY, signature TEXT NOT NULL, since INTEGER NOT NULL, all_armed INTEGER NOT NULL DEFAULT 0);
CREATE TABLE delete_armed (workspace TEXT NOT NULL, channel TEXT NOT NULL, armed_at INTEGER NOT NULL, PRIMARY KEY(workspace, channel));
CREATE TABLE delete_baseline (workspace TEXT NOT NULL, channel TEXT NOT NULL, root TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY(workspace, channel, root));
CREATE TABLE delete_brake (workspace TEXT PRIMARY KEY, queued INTEGER NOT NULL, tripped_at INTEGER NOT NULL);
INSERT INTO delete_epochs(workspace, signature, since, all_armed) SELECT workspace, '', enabled_at, 1 FROM builtin_workflow_steps WHERE step = 'delete';
