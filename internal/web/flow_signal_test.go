package web

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every served HTML page declares data-flow so the usability harness can
// tell which setup surface it is looking at, whichever page it lands on first.
func TestEveryPageDeclaresFlow(t *testing.T) {
	files, _ := filepath.Glob("templates/*.html")
	more, _ := filepath.Glob("*.go")
	files = append(files, more...)
	open := regexp.MustCompile(`<html[^>]*>`)
	for _, f := range files {
		if regexp.MustCompile(`_test\.go$`).MatchString(f) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range open.FindAll(b, -1) {
			decl := strings.ReplaceAll(string(m), `data-flow="{{if .Simple}}simple{{else}}legacy{{end}}"`, `data-flow="simple"`)
			if !regexp.MustCompile(`data-flow="(legacy|simple)"`).MatchString(decl) {
				t.Errorf("%s: %s lacks data-flow", f, m)
			}
		}
	}
}

func TestAdminRendersBothFlowMarkers(t *testing.T) {
	for _, simple := range []bool{false, true} {
		w := httptest.NewRecorder()
		(&App{}).render(w, page{Simple: simple})
		want := "legacy"
		if simple {
			want = "simple"
		}
		if !strings.Contains(w.Body.String(), `data-flow="`+want+`"`) {
			t.Fatalf("simple=%v: missing rendered flow", simple)
		}
	}
}
