-- A delete pending when the rule changes is carried into the new epoch only
-- on its original authorization (docs/design/v2-non-technical.md, #95).
ALTER TABLE delete_epochs ADD COLUMN rule TEXT NOT NULL DEFAULT '';
CREATE TABLE delete_carried (
  workspace TEXT NOT NULL,
  channel TEXT NOT NULL,
  root TEXT NOT NULL,
  epoch TEXT NOT NULL,
  origin_epoch TEXT NOT NULL,
  origin_rule TEXT NOT NULL,
  authorizers TEXT NOT NULL,
  hops INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (workspace, channel, root)
);
