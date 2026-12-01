-- The newest message of a channel, read from the platform after the delete
-- epoch began (unix microseconds as the platform dates its own messages; 0:
-- the channel was empty). A thread posted after it did not exist when the
-- epoch began, so no reaction on it is older than the rule (delete_fresh.go).
CREATE TABLE delete_heads (
  workspace TEXT NOT NULL,
  channel TEXT NOT NULL,
  epoch TEXT NOT NULL,
  newest INTEGER NOT NULL,
  PRIMARY KEY (workspace, channel)
);
