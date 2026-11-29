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

// Nothing a corpus message says is lost. Every message renders in one of
// three ways and no other: its text followed by all its pieces; its pieces
// alone, when the text is exactly one of its own pieces or all of them; or
// its text in place of its own pieces, which then say the same. That last
// "same" is judged here by the letters and digits alone, apart from the code
// under test. The test also counts how often a text beside blocks is shown
// once rather than twice, and how many of the twice-shown are repeats that an
// exact comparison left alone.
func TestCorpusLosesNothing(t *testing.T) {
	paths, err := filepath.Glob("../../../testdata/slack/corpus/*.json")
	if err != nil || len(paths) < 100 {
		t.Fatalf("missing corpus: %d %v", len(paths), err)
	}
	mention := regexp.MustCompile(`<@([UW][A-Z0-9]+)(?:\|[^<>]*)?>`)
	entity := strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
	said := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, entity.Replace(s))
	}
	shown := func(parts ...string) string {
		return mention.ReplaceAllString(strings.Join(parts, "\n"), "@$1")
	}
	once, both, alike, alone := 0, 0, 0, 0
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
			exact := strings.TrimSpace(text) == strings.TrimSpace(strings.Join(own, "\n"))
			for _, piece := range own {
				exact = exact || strings.TrimSpace(text) == strings.TrimSpace(piece)
			}
			switch {
			case text == "":
				if got != shown(pieces...) {
					t.Fatalf("%s: rendered %q, its pieces are %q", where, got, pieces)
				}
			case got == shown(pieces...) && exact:
				once++
			case len(own) > 0 && got == shown(append([]string{text}, pieces[len(own):]...)...) && said(text) == said(strings.Join(own, "\n")):
				once++
			case got == shown(append([]string{text}, pieces...)...):
				if len(own) == 0 {
					alone++
				} else {
					both++
					// A repeat that exactness did not recognise: allowed, counted.
					for _, piece := range append([]string{strings.Join(own, "\n")}, own...) {
						if said(text) == said(piece) {
							alike++
							break
						}
					}
				}
			default:
				t.Fatalf("%s: text %q with pieces %q rendered as %q", where, text, pieces, got)
			}
		}
	}
	t.Logf("corpus: %d texts beside blocks shown once, %d shown with their blocks (%d of those say the same by letters and digits), %d texts without blocks", once, both, alike, alone)
	if once < 10 || both < 20 || alone < 20 {
		t.Fatalf("corpus exercised %d texts shown once, %d shown with their blocks, %d shown alone", once, both, alone)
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
