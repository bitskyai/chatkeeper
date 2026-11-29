-- Which path wrote a run: 'schedule' for the batch delete an every_hours
-- schedule starts, '' for everything else. Rules, the dashboard and Logs
-- read scheduled runs by it.
ALTER TABLE cleanup_runs ADD COLUMN source TEXT NOT NULL DEFAULT '';
UPDATE cleanup_runs SET source='schedule' WHERE json_valid(report) AND (json_extract(report,'$.reason') LIKE 'Automatic cleanup%' OR json_extract(report,'$.reason') LIKE 'Starting automatic cleanup%');
