package web

import (
	"os"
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
	b, err := os.ReadFile("templates/layout.html")
	if err != nil {
		t.Fatal(err)
	}
	nav := string(b)
	for _, p := range []string{pageHome, pageWorkflow, pageSaved, pageActivity, pageSettings} {
		if !strings.Contains(nav, ">"+p+"<") {
			t.Errorf("page %q is not in the navigation", p)
		}
	}
	if got := wordsNeedReaction(ws); !strings.Contains(got, "🗄") {
		t.Errorf("no emoji in %q", got)
	}
}
