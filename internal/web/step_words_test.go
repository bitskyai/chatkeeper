package web

import (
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
