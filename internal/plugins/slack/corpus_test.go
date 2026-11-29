package slack_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/bitskyai/chatkeeper/internal/plugins/slack"
	"github.com/bitskyai/chatkeeper/internal/plugins/slack/slacktest"
	"github.com/bitskyai/chatkeeper/internal/search"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/internal/web"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func TestFormatCorpus(t *testing.T) {
	paths, err := filepath.Glob("../../../testdata/slack/corpus/*.json")
	if err != nil || len(paths) < 100 {
		t.Fatalf("missing corpus: %d %v", len(paths), err)
	}
	for _, path := range paths {
		for _, hostile := range []bool{false, true} {
			name := filepath.Base(path)
			if hostile {
				name += "/all-strings-xss"
			}
			t.Run(name, func(t *testing.T) {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if hostile {
					var source any
					if e := json.Unmarshal(raw, &source); e != nil {
						t.Fatal(e)
					}
					var inject func(any) any
					inject = func(v any) any {
						switch n := v.(type) {
						case string:
							return `corpusneedle <script>alert("all-fields")</script><img src=x onerror=alert(1)>`
						case []any:
							for i, v := range n {
								n[i] = inject(v)
							}
						case map[string]any:
							for k, v := range n {
								n[k] = inject(v)
							}
						}
						return v
					}
					raw, err = json.MarshalIndent(inject(source), "", "  ")
					if err != nil {
						t.Fatal(err)
					}
				}
				var response struct {
					Messages []pluginapi.Message `json:"messages"`
				}
				if err = json.Unmarshal(raw, &response); err != nil {
					t.Fatal(err)
				}
				fake := slacktest.New(t)
				fake.Overrides["conversations.replies"] = func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Write(raw)
				}
				ws := pluginapi.Workspace{ID: "fixture", Settings: pluginapi.Settings(`{"team_id":"TFIXTURE"}`)}
				s, err := (slack.Plugin{}).NewSession(context.Background(), ws, pluginapi.Env{Credentials: pluginapi.Credentials{"bot_token": "xoxb-synthetic"}, HTTP: fake.Client()})
				if err != nil {
					t.Fatal(err)
				}
				snap, err := s.Snapshot(context.Background(), "CFIXTURE", pluginapi.Root{TS: "100.000001", Raw: response.Messages[0]}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if (hostile || strings.Contains(path, "future_unknown") || strings.Contains(path, "list-limit")) && len(snap.Manifest.Gaps) == 0 {
					t.Fatal("missing per-item unrendered note")
				}
				dir := t.TempDir()
				store, err := storage.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				key := pluginapi.Key{Channel: "CFIXTURE", RootTS: "100.000001"}
				if _, err = store.Save(context.Background(), key, snap); err != nil {
					t.Fatal(err)
				}
				saved, err := store.Read(context.Background(), key)
				if err != nil {
					t.Fatal(err)
				}
				preserved := false
				for name, b := range saved.Documents {
					if strings.HasPrefix(name, "raw/") && bytes.Equal(b, raw) {
						preserved = true
					}
				}
				if !preserved {
					t.Fatal("source response bytes changed")
				}
				view := httptest.NewRecorder()
				web.New(map[string]web.Source{"fixture": {Store: store, Content: slack.Hooks{}}}, "").ServeHTTP(view, httptest.NewRequest("GET", "/view/fixture/CFIXTURE/100.000001", nil))
				if view.Code != 200 || strings.Contains(view.Body.String(), "<script>alert") || strings.Contains(view.Body.String(), "<img src=x") {
					t.Fatalf("unsafe viewer: status %d", view.Code)
				}
				text, err := (slack.Hooks{}).Text(context.Background(), saved.Messages[0], saved.Users)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(text, "corpusneedle") {
					// Exercise real FTS extraction in its private in-memory fallback; disk
					// archive persistence is asserted above and live CLI coverage uses disk indexes.
					idx := search.NewReadOnly(t.TempDir())
					defer idx.Close()
					if err = idx.Configure(context.Background(), map[string]search.Source{"fixture": {Path: dir, Content: slack.Hooks{}, Identity: "slack@corpus"}}); err != nil {
						t.Fatal(err)
					}
					result, err := idx.Search(context.Background(), search.Query{Q: "corpusneedle"})
					if err != nil || len(result.Results) == 0 {
						t.Fatalf("search missing: %+v %v", result, err)
					}
				}
			})
		}
	}
}

// Nothing a corpus message says is lost, and nothing is shown twice. All that
// its blocks and attachments say is there, in order. Its text is there too,
// whole, unless the blocks already say the same; and it is never there beside
// blocks that say the same. "The same" is judged here by the letters and
// digits alone, apart from the code under test.
func TestCorpusLosesAndRepeatsNothing(t *testing.T) {
	paths, err := filepath.Glob("../../../testdata/slack/corpus/*.json")
	if err != nil || len(paths) < 100 {
		t.Fatalf("missing corpus: %d %v", len(paths), err)
	}
	mention := regexp.MustCompile(`<@([UW][A-Z0-9]+)(?:\|[^<>]*)?>`)
	stale := regexp.MustCompile(`<([@#!][^<>|]*)\|[^<>]*>`)
	entity := strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
	said := func(s string) string {
		s = entity.Replace(stale.ReplaceAllString(s, "<$1>"))
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, s)
	}
	once, both, alone := 0, 0, 0
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Messages []pluginapi.Message `json:"messages"`
		}
		if json.Unmarshal(raw, &response) != nil {
			continue
		}
		for i, m := range response.Messages {
			where := filepath.Base(path) + " message " + strconv.Itoa(i)
			_, pieces, e := slack.Content(m)
			if e != nil {
				continue
			}
			_, own, _ := slack.Content(pluginapi.Message{"blocks": m["blocks"]})
			text, _ := m["text"].(string)
			got, err := (slack.Hooks{}).Text(context.Background(), m, nil)
			if err != nil {
				t.Fatal(err)
			}
			rest := got
			for _, piece := range pieces {
				piece = mention.ReplaceAllString(piece, "@$1")
				at := strings.Index(rest, piece)
				if at < 0 {
					t.Fatalf("%s: %q lost from %q", where, piece, got)
				}
				rest = rest[:at] + rest[at+len(piece):]
			}
			// What is left over is the message text, whole, or nothing.
			rest = strings.ReplaceAll(rest, "\n", "")
			shown := strings.ReplaceAll(mention.ReplaceAllString(text, "@$1"), "\n", "")
			same := said(text) == said(strings.Join(own, "\n"))
			for _, piece := range own {
				same = same || said(text) == said(piece)
			}
			switch {
			case text == "" && rest == "":
			case rest == shown && len(own) == 0:
				alone++
			case rest == shown && !same:
				both++
			case rest == shown:
				t.Fatalf("%s: text %q shown beside blocks that say the same, in %q", where, text, got)
			case rest == "" && same:
				once++
			case rest == "":
				t.Fatalf("%s: text %q lost from %q", where, text, got)
			default:
				t.Fatalf("%s: rendered %q beyond its content, in %q", where, rest, got)
			}
		}
	}
	if once < 10 || both < 20 || alone < 20 {
		t.Fatalf("corpus exercised %d texts left to their blocks, %d shown with differing blocks, %d shown alone", once, both, alone)
	}
}

func FuzzMessageDecoder(f *testing.F) {
	paths, _ := filepath.Glob("../../../testdata/slack/corpus/*.json")
	for _, p := range paths {
		b, e := os.ReadFile(p)
		if e != nil {
			f.Fatal(e)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		var v any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		if d.Decode(&v) != nil {
			return
		}
		m, _ := v.(map[string]any)
		if a, ok := m["messages"].([]any); ok && len(a) > 0 {
			m, _ = a[0].(map[string]any)
		}
		_, _ = (slack.Hooks{}).Text(context.Background(), m, nil)
		_, _, _ = slack.Content(m)
		_ = slack.Event(m)
		_ = slack.Name(m)
	})
}
