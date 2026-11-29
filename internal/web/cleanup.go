package web

import (
	"encoding/json"
	"github.com/bitskyai/chatkeeper/internal/cleanup"
)

// claimCleanupRun atomically excludes manual and scheduled runs for a workspace.
// A skipped run creates no row, preserving the scheduler's last-run time.
func (a *App) claimCleanupRun(id, reason string) (int64, error) {
	starting, _ := json.Marshal(cleanup.Report{Workspace: id, Reason: reason})
	result, err := a.db.Exec("INSERT INTO cleanup_runs(workspace,at,report,status) SELECT ?,unixepoch(),?,'running' WHERE NOT EXISTS (SELECT 1 FROM cleanup_runs WHERE workspace=? AND status='running')", id, string(starting), id)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return 0, err
	}
	return result.LastInsertId()
}
