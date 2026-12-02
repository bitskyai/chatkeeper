package web

import (
	"errors"
	"fmt"

	"github.com/bitskyai/chatkeeper/internal/core"
	"regexp"
	"strings"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// A step's refusal is read by a person in Slack: it must name only pages
// that exist, in words a non-technical person knows.
func TestStepSentencesNamePagesThatExist(t *testing.T) {
	ws := pluginapi.Workspace{Cleanup: pluginapi.CleanupPolicy{Approval: &pluginapi.Trigger{Reactions: []string{"file_cabinet"}}}}
	all := []string{
		wordsDeleteOff, wordsNotSaved, wordsNoReader, wordsOnlyDeleters, wordsNotRunning,
		wordsExportFolder, wordsCredential, wordsCleanupBusy, wordsChanged, pluginapi.StepsOffWords,
		wordsNeedReaction(ws), wordsNeedReaction(pluginapi.Workspace{}),
		wordsKept(ws, "archived owner trigger missing: add the delete-approval reaction as a listed owner, then refresh the archive"),
		wordsKept(ws, "no cleanup owners configured"),
		wordsKept(ws, "something odd"),
	}
	removed := regexp.MustCompile(`(?i)\b(Rules|Integrations|Logs|Advanced)\b|owner trigger|delete-approval|listed owner|refresh the archive|cleanup owner|from the source|Paste your token|blocked\)`)
	for _, s := range all {
		if m := removed.FindString(s); m != "" {
			t.Errorf("%q mentions %q", s, m)
		}
	}
	var nav strings.Builder
	if err := pages.ExecuteTemplate(&nav, "nav", nil); err != nil {
		t.Fatal(err)
	}
	labels := regexp.MustCompile(`>([^<]+)</a>`).FindAllStringSubmatch(nav.String(), -1)
	want := []string{pageHome, pageWorkflow, pageSaved, pageActivity, pageSettings}
	if len(labels) != len(want) {
		t.Fatalf("navigation has %d links, want %d", len(labels), len(want))
	}
	for i, p := range want {
		if labels[i][1] != p {
			t.Errorf("navigation link %d is %q, want %q", i, labels[i][1], p)
		}
	}
	if got := wordsNeedReaction(ws); !strings.Contains(got, "🗄") {
		t.Errorf("no emoji in %q", got)
	}
}

var jargon = regexp.MustCompile(`(?i)subtype|reconcile|opt-in|admin/owner|archive\b|cleanup|owner trigger|delete-approval|credential|context deadline|sql|panic|internal error|errno|\bnil\b|kept: `)

// Every reason a delete can be refused, as the engine and plugins word it,
// becomes a plain sentence that says what happened and what to do or where
// to look.
func TestKeptReasonsArePlain(t *testing.T) {
	ws := pluginapi.Workspace{Cleanup: pluginapi.CleanupPolicy{Approval: &pluginapi.Trigger{Reactions: []string{"file_cabinet"}}}}
	reasons := []string{
		"unsupported message subtype",
		"source already marked deleted; reconcile archive",
		"message belongs to another author; admin/owner opt-in required",
		"message author missing",
		"cleanup identity must be verified",
		"kept: 1 of 4 messages (from 1 person) can't be deleted with the current access, so nothing in this thread was deleted: message belongs to another author; admin/owner opt-in required",
		"kept: 1 of 4 messages can't be deleted with the current access: unsupported message subtype",
		"no cleanup owners configured",
		"archived owner trigger missing: add the delete-approval reaction as a listed owner, then refresh the archive",
		keptBefore, keptAll, keptOne, keptRule, keptOff, keptChannel, keptArchiveEmoji, keptArchiveRule,
		keptDeleteEmoji, keptApprovalEarly, keptApprovalGone, keptReply, keptCarryGone, keptCarryOther,
		"reaction removed",
		"totally unknown: sql: no rows xyz-secret",
	}
	pageNames := regexp.MustCompile(`\b(` + strings.Join([]string{pageHome, pageWorkflow, pageSaved, pageActivity, pageSettings}, "|") + `)\b`)
	for _, r := range reasons {
		got := wordsKept(ws, r)
		if !strings.HasPrefix(got, "Not deleted") {
			t.Errorf("%q: %q does not say what happened", r, got)
		}
		if m := jargon.FindString(got); m != "" {
			t.Errorf("%q: %q has jargon %q", r, got, m)
		}
		if strings.Contains(got, "xyz-secret") {
			t.Errorf("%q leaked into %q", r, got)
		}
		if !strings.HasSuffix(got, ".") {
			t.Errorf("%q: %q is not a sentence", r, got)
		}
		_ = pageNames
	}
}

// Every internal error that can leave a step is worded; an error nobody
// worded never reaches the platform as raw text.
func TestPlainStepError(t *testing.T) {
	known := []error{
		errBusy, errAccessUnknown, errWorkflowChanged, core.ErrNotCaptured,
		fmt.Errorf("wrapped: %w", errWorkflowChanged),
		sayErr(wordsDeleteOff), errors.New("panic"),
	}
	for _, e := range known {
		got := plainStepError(e)
		if got == nil {
			t.Fatalf("%v: nil", e)
		}
		msg := got.Error()
		if msg == "" || msg[0] < 'A' || msg[0] > 'Z' || !strings.HasSuffix(msg, ".") {
			t.Errorf("%v: %q is not a sentence", e, msg)
		}
		if m := jargon.FindString(msg); m != "" {
			t.Errorf("%v: %q has jargon %q", e, msg, m)
		}
	}
	if plainStepError(nil) != nil {
		t.Error("nil error must stay nil")
	}
	c := &pluginapi.ConfirmError{Prompt: "p"}
	if _, ok := pluginapi.NeedsConfirmation(plainStepError(c)); !ok {
		t.Error("a confirmation request must pass through")
	}
}

func TestUnknownErrorRawTextNeverReachesSlack(t *testing.T) {
	raw := errors.New("pq: connection refused to 10.0.0.7:5432 token xoxb-secret-123 /var/lib/chatkeeper/x.db")
	for _, e := range []error{raw, fmt.Errorf("saving: %w", raw)} {
		got := plainStepError(e).Error()
		for _, leak := range []string{"pq:", "10.0.0.7", "xoxb", "/var/lib", "connection refused"} {
			if strings.Contains(got, leak) {
				t.Errorf("%q leaks %q", got, leak)
			}
		}
		if got != wordsUnknown {
			t.Errorf("got %q, want the generic sentence", got)
		}
	}
	ws := pluginapi.Workspace{}
	if got := wordsKept(ws, "kept: raw internal xoxb-secret"); strings.Contains(got, "xoxb") || strings.Contains(got, "raw internal") {
		t.Errorf("unknown kept reason leaked: %q", got)
	}
}
