package search

import (
	"context"
	"errors"
	"testing"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

// Text queries are words someone typed (a workflow step's "Search for"), not
// FTS5 syntax: punctuation such as a URL's colon must not break the search.
func TestTextQueryWithSyntaxCharactersFindsThread(t *testing.T) {
	s, st, _ := corpus(t)
	ctx := context.Background()
	k := pluginapi.Key{Channel: "CFIXTURE", RootTS: "200.000001"}
	v, e := st.Read(ctx, k)
	if e != nil {
		t.Fatal(e)
	}
	v.Documents = nil
	v.Messages[0]["text"] = `see https://example.test/archives/C000/p1700000000000100 for Q4: plan, the foo-bar "quote" a AND (x) note x² Cafe\u0301 naïve`
	if _, e := st.Save(ctx, k, *v); e != nil {
		t.Fatal(e)
	}
	if e := s.Sync(ctx, "one", k); e != nil {
		t.Fatal(e)
	}
	for _, q := range []string{
		"https://example.test/archives/C000/p1700000000000100",
		"Q4: plan",
		`"quote`,
		"foo-bar",
		"a AND",
		"(x",
		"foo-bar plan",
		"plan^",
		"note*",
		"x² café",
		"東京",
	} {
		p, e := s.Search(ctx, Query{Q: q, Text: true})
		if e != nil || len(p.Results) == 0 {
			t.Fatalf("%q: %+v %v", q, p, e)
		}
	}
	for _, q := range []string{"https://example.test/archives/C999", "Q5: plan", "plan OR zzzmissing", "plan NEAR zzzmissing", "arch*", "body:zzz", "body:note", "^plan zzzmissing", "NOT plan"} {
		p, e := s.Search(ctx, Query{Q: q, Text: true})
		if e != nil || len(p.Results) != 0 {
			t.Fatalf("%q matched: %+v %v", q, p, e)
		}
	}
	// Nothing to search for is still an unreadable search.
	for _, q := range []string{`"`, "*", "(", ": -"} {
		if _, e := s.Search(ctx, Query{Q: q, Text: true}); !errors.Is(e, ErrNoWords) || !errors.Is(e, ErrQuery) {
			t.Fatalf("%q: %v", q, e)
		}
	}
	// Without Text the query stays FTS5, as the API and MCP document.
	if _, e := s.Search(ctx, Query{Q: "Q4: plan"}); !errors.Is(e, ErrQuery) {
		t.Fatal(e)
	}
}
