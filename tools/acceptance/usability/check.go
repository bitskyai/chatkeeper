//go:build !noslack

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const missing = "NOT YET IMPLEMENTED"

// deferred is the outcome of a task the design itself postpones: it names
// an approved fallback that is in effect, so it is neither a pass nor
// missing work, and every summary shows it with its reason. A task asks for
// it by returning a detail that starts with deferredPrefix. Only T22 does.
const (
	deferred       = "DEFERRED"
	deferredPrefix = deferred + ": "
)

// tally counts the results that are not passes. deferrals holds one
// "task: reason" per deferred task.
type tally struct {
	failed, incomplete int
	deferrals          []string
}

func (r report) tally() (t tally) {
	for _, v := range r.Results {
		switch v.Status {
		case "FAIL":
			t.failed++
		case missing:
			t.incomplete++
		case deferred:
			t.deferrals = append(t.deferrals, v.ID+": "+redact(v.Detail))
		}
	}
	return t
}

// fails says whether the run fails. A deferral never fails it.
func (t tally) fails(strict bool) bool { return t.failed > 0 || (strict && t.incomplete > 0) }

func (t tally) String() string {
	s := fmt.Sprintf("%d failed, %d NOT YET IMPLEMENTED, %d DEFERRED", t.failed, t.incomplete, len(t.deferrals))
	if len(t.deferrals) > 0 {
		s += " (" + strings.Join(t.deferrals, "; ") + ")"
	}
	return s
}

type result struct {
	ID          string   `json:"task"`
	Status      string   `json:"status"`
	Detail      string   `json:"detail"`
	Seconds     float64  `json:"wall_seconds"`
	Clicks      int      `json:"clicks"`
	Pastes      int      `json:"pastes"`
	Typed       int      `json:"typed_chars"`
	Screens     int      `json:"screens"`
	Screenshots []string `json:"screenshots"`
	Guesses     []string `json:"guesses"`
}
type report struct {
	Mode    string   `json:"mode"`
	Results []result `json:"results"`
}

var tokens = regexp.MustCompile(`\b(?:xox[bpars]-|xapp-)[A-Za-z0-9_-]+`)

func redact(s string) string { return tokens.ReplaceAllString(s, "[REDACTED]") }

var forbidden = []struct {
	name string
	re   *regexp.Regexp
}{
	{"id", regexp.MustCompile(`\b[TCUBAFDGW][A-Z0-9]{8,}\b`)},
	{"raw timestamp", regexp.MustCompile(`\b[0-9]{10}\.[0-9]{6}\b`)},
	{"scope", regexp.MustCompile(`\b[a-z][a-z_.]*:(?:read|write|history|join|manage)\b`)},
	{"JSON", regexp.MustCompile(`\{\s*"[^"\n]+"\s*:`)},
	{"status code", regexp.MustCompile(`(?i)(?:\b(?:HTTP\s*|status(?:\s+code)?\s*[:=]?\s*)[1-5][0-9]{2}\b|\b[45][0-9]{2}\s+(?:forbidden|unauthorized|not found|bad request|internal server error)\b)`)},
}

// violations lists what s may not show; on a simple page that includes
// every banned word.
func violations(s string, simple bool) []string { return copyViolations(s, simple, true) }

func copyViolations(s string, simple, legacy bool) []string {
	var out []string
	for _, f := range forbidden {
		if f.re.MatchString(s) {
			if f.name == "id" {
				found := false
				for _, id := range f.re.FindAllString(s, -1) {
					if strings.ContainsAny(id, "0123456789") {
						found = true
					}
				}
				if !found {
					continue
				}
			}
			out = append(out, f.name)
		}
	}
	if simple {
		words := simpleWords
		if legacy {
			words = append(slices.Clone(words), legacyWords...)
		}
		for _, w := range words {
			if regexp.MustCompile(`(?i)\b` + w + `\b`).MatchString(s) {
				out = append(out, w)
			}
		}
	}
	return out
}

// simpleWords are the product's old words, banned on every simple page.
var simpleWords = []string{"cleanup", "approval", "source"}

// legacyWords are banned on a simple page until the redesign rebuilds it:
// "workflow" and "trigger" become the product's own words page by page, as
// each page is added to rebuiltPages. Until then the only "Workflow" a
// simple page shows is the navigation's link to the page.
var legacyWords = []string{"workflow", "trigger"}

// navCopy is the main navigation as a page's visible text.
var navCopy = regexp.MustCompile(`Home\s*Workflow\s*Saved threads\s*Activity\s*Settings`)

// pageViolations lists what the visible copy of the page at route may not
// show. A page not rebuilt yet is held to the list it always was, read
// without the navigation's link names; a rebuilt one to the redesign's.
func pageViolations(route, copy string) []string {
	simple := simpleCopyPage(route, "")
	if rebuiltPage(route) {
		return append(copyViolations(copy, simple, false), rebuiltViolations(copy)...)
	}
	return copyViolations(navCopy.ReplaceAllString(copy, ""), simple, true)
}

// rebuiltWords are banned on every page the redesign has rebuilt
// (docs/design/v2-non-technical.md, section 2), outside Activity's
// technical view. The one exception: the update-the-app panel may say
// "App Manifest", the name of the page the person has to find.
var rebuiltWords = []string{"socket mode", "manifest", "plugin", "polling", "epoch"}

var appManifest = regexp.MustCompile(`(?i)\bapp manifest\b`)

// rebuiltPages are the routes held to rebuiltWords. Each tasks_<area>.go
// adds the pages its pull request rebuilt, in its init.
var rebuiltPages = map[string]bool{}

func rebuiltPage(route string) bool {
	// The three setup screens share /setup and its sub-addresses.
	if strings.HasPrefix(route, "/setup/") && rebuiltPages["/setup"] {
		return true
	}
	return rebuiltPages[route] || rebuiltPages[strings.TrimSuffix(route, "/")]
}

// rebuiltViolations lists the rebuiltWords a rebuilt page shows.
func rebuiltViolations(s string) []string {
	var out []string
	s = appManifest.ReplaceAllString(s, "")
	for _, w := range rebuiltWords {
		if regexp.MustCompile(`(?i)\b` + strings.ReplaceAll(w, " ", `\s+`) + `s?\b`).MatchString(s) {
			out = append(out, w)
		}
	}
	return out
}
func budget(r result) string {
	switch r.ID {
	case "T1":
		if r.Seconds > 180 || r.Clicks > 15 || r.Pastes != 2 || r.Typed != 0 || r.Screens != 3 {
			return "requires ≤180s, ≤15 clicks, exactly two pastes, no typing, three screens"
		}
	case "T2":
		if r.Seconds > 10 || r.Clicks != 0 {
			return "requires ≤10s and zero clicks"
		}
	case "T3":
		if r.Clicks > 3 || r.Seconds > 30 {
			return "requires ≤3 clicks and ≤30s"
		}
	case "T4":
		if r.Clicks != 1 {
			return "requires one click"
		}
	case "T5":
		if r.Clicks > 4 {
			return "requires ≤4 clicks"
		}
	case "T6":
		if r.Clicks > 5 {
			return "requires ≤5 clicks"
		}
	case "T7", "T7-bot", "T7-user", "T7-channel":
		if r.Seconds > 60 {
			return "requires ≤60s per repair"
		}
	case "T8":
		if r.Clicks > 2 {
			return "requires ≤2 clicks"
		}
	}
	return ""
}
func (r report) write(dir string) error {
	b, e := json.MarshalIndent(r, "", "  ")
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(dir, "report.json"), []byte(redact(string(b))+"\n"), 0600); e != nil {
		return e
	}
	var md strings.Builder
	fmt.Fprintf(&md, "# Usability acceptance (%s)\n\nNOT YET IMPLEMENTED is incomplete acceptance, never a pass. DEFERRED is a task the design postpones under an approved fallback: not a pass, listed with its reason, and it does not fail a strict run. Live mode uses a disposable channel; synthetic results are not live proof.\n\nSummary: %s\n\n|Task|Result|Seconds|Clicks|Pastes|Typed|Screens|Evidence|\n|---|---|---:|---:|---:|---:|---:|---|\n", r.Mode, strings.ReplaceAll(r.tally().String(), "|", "/"))
	for _, v := range r.Results {
		fmt.Fprintf(&md, "|%s|%s|%.2f|%d|%d|%d|%d|%s|\n", v.ID, v.Status, v.Seconds, v.Clicks, v.Pastes, v.Typed, v.Screens, strings.ReplaceAll(redact(v.Detail), "|", "/"))
	}
	fmt.Fprintln(&md, "\n## Screenshots")
	for _, v := range r.Results {
		if strings.HasPrefix(v.ID, "COPY-") {
			continue
		}
		for _, p := range v.Screenshots {
			fmt.Fprintf(&md, "\n- [%s](%s)", p, p)
		}
	}
	return os.WriteFile(filepath.Join(dir, "report.md"), []byte(md.String()), 0600)
}

func simpleCopyPage(route, _ string) bool {
	return route == "/" || route == "/setup" || strings.HasPrefix(route, "/setup/") || route == "/workflow" || strings.HasPrefix(route, "/workflow/") || route == "/dashboard" || strings.HasPrefix(route, "/dashboard/")
}

// copyExempt names the only page whose visible copy is not checked:
// Activity (it was called Logs), by route. Nothing a page declares about
// itself can exempt it.
func copyExempt(route string) bool { return route == "/activity" || route == "/activity/" }

func (h *harness) uiMissing(detail string) error {
	got, e := h.unavailable(detail)
	if e != nil {
		return e
	}
	return errors.New(got)
}
