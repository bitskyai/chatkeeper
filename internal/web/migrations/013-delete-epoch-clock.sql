-- A reading of the platform's clock taken after the delete epoch began (unix
-- seconds, 0: none yet). A thread posted after it was not marked before the
-- rule (delete_fresh.go).
ALTER TABLE delete_epochs ADD COLUMN platform_since INTEGER NOT NULL DEFAULT 0;
