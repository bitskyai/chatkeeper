package web

import (
	"context"
	"errors"
	"strings"

	"github.com/bitskyai/chatkeeper/internal/core"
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

	// wordsStepConnection: capture keeps running because the connection
	// that keeps steps arriving during a delete did not open.
	wordsStepConnection = "ChatKeeper did not delete yet: it could not open the extra connection that keeps workflow steps arriving while it deletes. Nothing was changed. Run the workflow again in a minute."

	wordsNotCaptured = "ChatKeeper does not save this channel. Open " + pageSettings + " to add it, and invite the app to the channel."

	wordsSourceMissing = "ChatKeeper could not find that message. It may have been deleted, or the app cannot read that channel. Invite the app to the channel, then run the workflow again."

	wordsCaptureBusy = "ChatKeeper is not ready to save threads right now. Open " + pageHome + " to see why, then run the workflow again."

	wordsTooSlow = "Saving the thread took too long and may still finish. Open " + pageSaved + " to check, then run the workflow again if it is not there."

	wordsCaptureFailed = "ChatKeeper could not read that thread from the chat. Open " + pageActivity + " to see what happened, then run the workflow again."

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

// wordsUnknown is what a step says when it fails for a reason ChatKeeper has
// no sentence for. The raw error goes to the technical log only.
var wordsUnknown = "ChatKeeper could not finish this step. Open " + pageActivity + " to see what happened, then run the workflow again."

// keptSentence maps the reasons a delete is refused, in the words ChatKeeper
// and its platform plugins use internally, to sentences for a person. The
// first entry whose text the reason contains wins.
var keptSentences = []struct{ match, say string }{
	{"another author", "Not deleted: the thread has messages from other people, and ChatKeeper is not allowed to delete those. Open " + pageSettings + " to see what ChatKeeper may delete."},
	{"can't be deleted", "Not deleted: some messages in the thread can't be deleted with the access ChatKeeper has, so it left the whole thread. Open " + pageSettings + " to see what ChatKeeper may delete."},
	{"author missing", "Not deleted: ChatKeeper could not tell who wrote one of the messages. Open " + pageActivity + " to see the thread."},
	{"unsupported message subtype", "Not deleted: the thread has a kind of message (such as a join notice or a system message) that ChatKeeper does not delete, so it left the whole thread."},
	{"reconcile archive", "Not deleted: this thread was already deleted from the chat, so there is nothing left to delete. Open " + pageSaved + " to see the saved copy."},
	{"cleanup identity must be verified", "Not deleted: ChatKeeper could not confirm who it deletes as. Open " + pageHome + " and follow the note about deleting."},
	{"no cleanup owners", "Not deleted: nobody is allowed to delete yet. Open " + pageWorkflow + " and choose who may delete."},
	{keptBefore, "Not deleted: the thread was reacted to before Delete was turned on. React again, then run the workflow again."},
	{keptAll, "Not deleted: you chose to keep every saved thread. Open " + pageWorkflow + " to change that."},
	{keptOne, "Not deleted: you chose to keep this thread."},
	{keptRule, "Not deleted: the rule changed before the thread was deleted. Open " + pageWorkflow + " to check it, then run the workflow again."},
	{keptOff, "Not deleted: Delete was turned off before the thread was deleted. Open " + pageWorkflow + " to turn it on."},
	{keptChannel, "Not deleted: this channel is no longer in your rule. Open " + pageWorkflow + " to add it back."},
	{keptArchiveEmoji, "Not deleted: the reaction that saves threads changed before this one was deleted. Open " + pageWorkflow + " to check it."},
	{keptArchiveRule, "Not deleted: your rule no longer saves this thread. Open " + pageWorkflow + " to check it."},
	{keptDeleteEmoji, "Not deleted: the delete reaction changed before this thread was deleted. React again with the current one."},
	{keptApprovalEarly, "Not deleted: the reaction was made before its author was allowed to delete. Ask them to react again."},
	{keptApprovalGone, "Not deleted: the delete reaction no longer counts under the new rule. React again."},
	{keptReply, "Not deleted: the delete reaction is on a reply, and only the thread's first message counts. React to the first message."},
	{keptCarryGone, "Not deleted: the reaction that approved the delete was removed. React again."},
	{keptCarryOther, "Not deleted: the reaction that approved the delete was removed, and an older reaction does not count. React again."},
	{"archive incomplete", "Not deleted: ChatKeeper has not finished saving everything in this thread, such as a file it could not download yet. Open " + pageSaved + " to see it, then run the workflow again later."},
	{"rate limit", "Not deleted: the chat asked ChatKeeper to slow down. Run the workflow again in a few minutes."},
	{"requires a later retry", "Not deleted: the chat asked ChatKeeper to slow down. Run the workflow again in a few minutes."},
	{"live message differs", "Not deleted: a message was edited in the chat after it was saved. Run the workflow again to save the new version, then delete."},
	{"live thread has foreign", "Not deleted: the thread in the chat has changed since it was saved. Run the workflow again to save it again."},
	{"incomplete live thread", "Not deleted: ChatKeeper could not read every reply in the chat. Run the workflow again in a minute."},
	{"unexplained missing source", "Not deleted: a message in this thread has disappeared from the chat since it was saved. Run the workflow again to save it again."},
	{"source root disappeared", "Not deleted: the thread's first message disappeared from the chat before ChatKeeper finished. Open " + pageSaved + " to see the saved copy."},
	{"archive changed during", "Not deleted: the saved copy changed while ChatKeeper was checking it. Run the workflow again."},
	{"live owner trigger missing", "Not deleted: the delete reaction is no longer on the thread's first message. React to it again, then run the workflow again."},
	{"live delete approval missing", "Not deleted: the delete reaction is no longer on every message that needs it. React again, then run the workflow again."},
	{"cannot verify complete live thread", "Not deleted: ChatKeeper could not read the thread in the chat to check it. Run the workflow again in a minute."},
	{"pending retained", "Not deleted yet: ChatKeeper could not tell whether the chat deleted every message. It checks again by itself. Open " + pageActivity + " to see."},
	{"cleanup API refused", "Not deleted: the chat refused the delete. Open " + pageHome + " and follow the note about deleting."},
	{"cleanup retry limit", "Not deleted: the chat kept refusing, so ChatKeeper stopped. Run the workflow again in a few minutes."},
	{"requires an admin/owner", "Not deleted: deleting other people's messages needs an admin's access. Open " + pageSettings + " to check what ChatKeeper may delete."},
	{"requires a bot or user credential", "Not deleted: ChatKeeper has no permission to delete. Open " + pageHome + " and follow the note about deleting."},
	{"cleanup identity", "Not deleted: ChatKeeper could not confirm who it deletes as. Open " + pageHome + " and follow the note about deleting."},
	{"cleanup admin verification", "Not deleted: ChatKeeper could not confirm who it deletes as. Open " + pageHome + " and follow the note about deleting."},
	{"boundary mismatch", "Not deleted: this thread is not in the workspace ChatKeeper deletes from. Open " + pageSettings + " to check it."},
	{"cleanup disabled", "Not deleted: Delete is switched off. Open " + pageWorkflow + ", turn on Delete, then run the workflow again."},
	{"no delete approval reaction", "Not deleted: no delete reaction is chosen yet. Open " + pageWorkflow + " and choose one."},
	{"no individually approved", "Not deleted: no message in this thread has the delete reaction. React to the message, then run the workflow again."},
	{"unresolved source deletion", "Not deleted: an earlier delete of this thread has not finished. Run the workflow again in a few minutes, or open " + pageActivity + " to see."},
	{"archive integrity", "Not deleted: ChatKeeper could not check its saved copy of this thread. Open " + pageSaved + " to see it."},
	{"cannot enumerate", "Not deleted: ChatKeeper could not read its saved threads. Open " + pageHome + " to see why."},
	{"durable directory sync", "Not deleted: deleting is not available on this computer. Open " + pageSettings + " to see what ChatKeeper may delete."},
	{"invalid cleanup journal", "Not deleted: ChatKeeper's record of this delete could not be read. Open " + pageActivity + " to see."},
	{"preview changed", "Not deleted: the thread changed while ChatKeeper was checking it. Run the workflow again."},
	{"invalid message age", "Not deleted: ChatKeeper could not read when a message was written, so it left the thread. Open " + pageActivity + " to see."},
	{"cleanup requires archive", "Not deleted: ChatKeeper could not check the saved copy before deleting. Run the workflow again."},
	{"cleanup driver", "Not deleted: ChatKeeper could not start the delete. Open " + pageHome + " to see why."},
	{"cleanup request failed", "Not deleted: ChatKeeper could not send the delete to the chat. Run the workflow again in a minute."},
	{"reaction removed", "Not deleted: the reaction was removed. React again, then run the workflow again."},
}

// wordsKept turns the reason a delete was refused into a sentence for a
// person. A reason ChatKeeper has no sentence for gets wordsUnknown: the
// reason itself is never shown.
func wordsKept(ws pluginapi.Workspace, reason string) string {
	if strings.Contains(reason, "owner trigger missing") || strings.Contains(reason, "delete-approval") {
		return wordsNeedReaction(ws)
	}
	for _, k := range keptSentences {
		if strings.Contains(reason, k.match) {
			return k.say
		}
	}
	return wordsKeptUnknown
}

// wordsKeptUnknown is wordsKept's last resort for a reason with no sentence.
// A test requires every known reason to get a specific one instead.
var wordsKeptUnknown = "Not deleted: ChatKeeper kept this thread. Open " + pageActivity + " to see why."

// plainStepError is the last stop before a step's error reaches the platform:
// an error that is already a sentence (said) or a request to confirm passes
// through, a few known internal errors are worded, and anything else becomes
// wordsUnknown. The raw text is only ever logged.
func plainStepError(err error) error {
	if err == nil {
		return nil
	}
	var s said
	if errors.As(err, &s) {
		return s
	}
	if _, ok := pluginapi.NeedsConfirmation(err); ok {
		return err
	}
	switch {
	case errors.Is(err, errWorkflowChanged):
		return sayErr(wordsChanged)
	case errors.Is(err, core.ErrNotCaptured):
		return sayErr(wordsNotCaptured)
	case errors.Is(err, core.ErrSourceMissing):
		return sayErr(wordsSourceMissing)
	case errors.Is(err, core.ErrCaptureNotRunning), errors.Is(err, core.ErrCaptureNoResponse), errors.Is(err, core.ErrInterrupted):
		return sayErr(wordsCaptureBusy)
	case errors.Is(err, core.ErrArchiveTimeout), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return sayErr(wordsTooSlow)
	case errors.Is(err, core.ErrCaptureFailed):
		return sayErr(wordsCaptureFailed)
	}
	return sayErr(wordsUnknown)
}

const confirmDeletePrompt = "delete this saved thread"

// said is an error that is already a sentence for a person: it starts with a
// capital and ends with a full stop, which Go's error style forbids.
type said string

func (s said) Error() string { return string(s) }

func sayErr(s string) error { return said(s) }
