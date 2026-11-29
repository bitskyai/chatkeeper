CREATE TABLE export_files (workspace TEXT NOT NULL, dir TEXT NOT NULL, rel TEXT NOT NULL, channel TEXT NOT NULL, root TEXT NOT NULL, sha256 TEXT NOT NULL, updated INTEGER NOT NULL, PRIMARY KEY(workspace, dir, rel));
CREATE INDEX export_files_thread ON export_files(workspace, dir, channel, root);
