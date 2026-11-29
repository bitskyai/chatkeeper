//go:build !noslack

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const missing = "NOT YET IMPLEMENTED"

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

func violations(s string, simple bool) []string {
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
		for _, w := range []string{"cleanup", "approval", "workflow", "source", "trigger"} {
			if regexp.MustCompile(`(?i)\b` + w + `\b`).MatchString(s) {
				out = append(out, w)
			}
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
	fmt.Fprintf(&md, "# Usability acceptance (%s)\n\nNOT YET IMPLEMENTED is incomplete acceptance, never a pass. Live mode uses a disposable channel; synthetic results are not live proof.\n\n|Task|Result|Seconds|Clicks|Pastes|Typed|Screens|Evidence|\n|---|---|---:|---:|---:|---:|---:|---|\n", r.Mode)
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
	return route == "/" || route == "/setup" || strings.HasPrefix(route, "/setup/") || route == "/rules" || strings.HasPrefix(route, "/rules/") || route == "/dashboard" || strings.HasPrefix(route, "/dashboard/")
}

// copyExempt names the only page whose visible copy is not checked: Logs,
// by route. Nothing a page declares about itself can exempt it.
func copyExempt(route string) bool { return route == "/logs" || route == "/logs/" }

func (h *harness) uiMissing(detail string) error {
	got, e := h.unavailable(detail)
	if e != nil {
		return e
	}
	return errors.New(got)
}
