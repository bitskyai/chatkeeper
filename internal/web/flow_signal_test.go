package web

import (
	"os"
	"path/filepath"
	"regexp"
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
			if !regexp.MustCompile(`data-flow="(legacy|simple)"`).Match(m) {
				t.Errorf("%s: %s lacks data-flow", f, m)
			}
		}
	}
}
