package web

import (
	"reflect"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// deletionPolicy is every setting a deletion from the source depends on:
// workflow mode and steps, the archive trigger, the whole cleanup policy
// (enabled, minimum age, scope, who may approve and with which reaction,
// whose messages may go), and where the archive and exports live. Both the
// built-in workflow and workflow-builder deletes compare it, through
// revalidateDeletion, right before anything is deleted.
type deletionPolicy struct {
	Builtin       bool
	WorkflowSteps bool
	Workflow      pluginapi.BuiltinWorkflow
	Trigger       pluginapi.Trigger
	Cleanup       pluginapi.CleanupPolicy
	Storage       string
	ExportDir     string
	Channels      []string
	AutoChannels  bool
}

func deletionPolicyOf(ws pluginapi.Workspace) deletionPolicy {
	return deletionPolicy{ws.Builtin(), ws.WorkflowSteps, ws.Workflow, ws.Trigger, ws.Cleanup, ws.Storage, ws.ExportDir, ws.Channels, ws.AutoChannels}
}

// revalidateDeletion returns errWorkflowChanged unless the workspace's
// current configuration still allows a delete authorized under authorized:
// every deletion setting unchanged, cleanup on, and the deleting mode still
// active (the built-in Delete step, or workflow-builder steps).
func (a *App) revalidateDeletion(authorized pluginapi.Workspace) error {
	cur, ok := a.Manager.Entry(authorized.ID)
	if !ok {
		return errWorkflowChanged
	}
	ws := cur.Workspace
	if !reflect.DeepEqual(deletionPolicyOf(ws), deletionPolicyOf(authorized)) || !ws.Cleanup.Enabled {
		return errWorkflowChanged
	}
	if authorized.Builtin() && !stepEnabled(ws, stepDelete) || !authorized.Builtin() && !ws.WorkflowSteps {
		return errWorkflowChanged
	}
	return nil
}
