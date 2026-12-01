package web

import (
	"strings"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// The pages a person can be sent to. Every sentence a workflow step shows
// when it refuses or fails names a page through these constants, so a
// renamed page is fixed in one place (step_words_test.go checks them against
// the navigation).
const (
	pageHome     = pluginapi.PageHome
	pageWorkflow = pluginapi.PageWorkflow
	pageSaved    = pluginapi.PageSaved
	pageActivity = pluginapi.PageActivity
	pageSettings = pluginapi.PageSettings
)

// Plain sentences for a step that says no. Each says what happened, where
// to look and what to do.
var (
	wordsDeleteOff = "Not deleted: Delete is switched off. In ChatKeeper open " + pageWorkflow + ", turn on Delete, then run the workflow again."

	wordsNotSaved = "Not deleted: this thread is not saved yet. Put the Archive thread step before this one, then run the workflow again."

	wordsNoReader = "Set the step's Person running the workflow to the person who reacted. ChatKeeper asks them to click Confirm before it shares a saved thread."

	wordsOnlyDeleters = "Only people allowed to delete can use this step. Open " + pageWorkflow + " to see who they are, or set the step's person to the person who reacted."

	wordsNotRunning = "This ChatKeeper workspace is not running. Open " + pageHome + " to see why."

	wordsExportFolder = "The thread is saved, but ChatKeeper could not write the file. Open " + pageSettings + ", then Folder, and check the folder."

	wordsCredential = "ChatKeeper cannot delete right now: its permission to delete is missing or no longer valid. Open " + pageHome + " and follow the note about deleting."

	wordsCleanupBusy = "ChatKeeper is busy with another delete. Run the workflow again in a minute."

	wordsChanged = "Nothing was deleted because the Delete settings changed while you confirmed. Run the workflow again."
)

// wordsNeedReaction says which reaction the thread's first message needs
// before it may be deleted, in the emoji the person sees.
func wordsNeedReaction(ws pluginapi.Workspace) string {
	glyph := emojiOf(ws.CleanupApproval().Reactions)
	if glyph == "" {
		glyph = emojiOf(ws.Trigger.Reactions)
	}
	what := "the delete reaction"
	if glyph != "" {
		what = "your " + glyph + " reaction"
	}
	return "Not deleted: the thread's first message needs " + what + " (from you or someone allowed to delete). React to it, then run the workflow again."
}

func emojiOf(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return emojiGlyph(names[0], nil)
}

// wordsKept turns the reason a delete was refused into a sentence, or says
// to look at Activity when it is not one ChatKeeper can word.
func wordsKept(ws pluginapi.Workspace, reason string) string {
	switch {
	case strings.Contains(reason, "owner trigger missing"), strings.Contains(reason, "delete-approval"):
		return wordsNeedReaction(ws)
	case strings.Contains(reason, "no cleanup owners"):
		return "Not deleted: nobody is allowed to delete yet. Open " + pageWorkflow + " and choose who may delete."
	case strings.HasPrefix(reason, "kept: "):
		return "Not deleted: " + strings.TrimSuffix(strings.TrimPrefix(reason, "kept: "), ".") + ". Open " + pageActivity + " for details."
	}
	return "Not deleted: ChatKeeper kept this thread. Open " + pageActivity + " to see why."
}

const confirmDeletePrompt = "delete this saved thread"

// said is an error that is already a sentence for a person: it starts with a
// capital and ends with a full stop, which Go's error style forbids.
type said string

func (s said) Error() string { return string(s) }

func sayErr(s string) error { return said(s) }
