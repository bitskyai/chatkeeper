package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestPlatformBoundaries(t *testing.T) {
	root := "../.."
	banned := regexp.MustCompile(`(?i)(slack|discord|telegram)`)
	e := filepath.WalkDir(root, func(name string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == ".superpowers" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, name)
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(name, "_test.go") {
			return nil
		}
		inside := strings.HasPrefix(rel, "internal/plugins/")
		// The standalone platform acceptance driver is outside the shipped core.
		acceptance := strings.HasPrefix(rel, "tools/acceptance/usability/")
		if strings.HasSuffix(name, ".go") {
			f, e := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if e != nil {
				return e
			}
			if !inside && !acceptance {
				ast.Inspect(f, func(n ast.Node) bool {
					if id, ok := n.(*ast.Ident); ok && banned.MatchString(id.Name) {
						t.Errorf("platform identifier outside plugin: %s: %s", rel, id.Name)
					}
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						value, _ := strconv.Unquote(lit.Value)
						if banned.MatchString(value) {
							t.Errorf("platform string outside plugin: %s", rel)
						}
					}
					return true
				})
			}
			for _, im := range f.Imports {
				value, _ := strconv.Unquote(im.Path.Value)
				if strings.Contains(value, "/internal/plugins/") {
					if acceptance {
						continue
					}
					if strings.HasPrefix(rel, "cmd/") && strings.HasSuffix(value, "/internal/plugins/all") {
						continue
					}
					if strings.HasPrefix(rel, "internal/plugins/all/") {
						continue
					}
					if !inside && !acceptance {
						t.Errorf("plugin import outside composition root: %s", rel)
					} else {
						parts := strings.Split(rel, "/")
						own := "/internal/plugins/" + parts[2]
						if !strings.HasSuffix(value, own) && !strings.Contains(value, own+"/") {
							t.Errorf("cross-plugin import: %s", rel)
						}
					}
				}
				if inside && !strings.HasPrefix(rel, "internal/plugins/all/") && strings.Contains(value, "github.com/bitskyai/chatkeeper/internal/") && !strings.Contains(value, "/internal/plugins/") {
					t.Errorf("plugin imports host implementation: %s", rel)
				}
				if strings.HasPrefix(rel, "internal/core/") && strings.Contains(value, "/internal/cleanup") {
					t.Errorf("archive runtime imports cleanup")
				}
			}
		} else if strings.HasSuffix(name, ".html") || strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".css") {
			if !inside && !acceptance {
				b, e := os.ReadFile(name)
				if e != nil {
					return e
				}
				if banned.Match(b) {
					t.Errorf("platform asset outside plugin: %s", rel)
				}
			}
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
}

// Error text, pages, help and docs may only send people to pages that exist.
// Settings has two sub-pages, Integrations and Advanced, written
// "Settings > Name"; everything else is on Rules. The old Workflow, Workflow steps, Cleanup and "Delete from ..."
// settings pages and the "Stop automatic cleanup" button are gone.
func TestNoReferenceToRemovedPages(t *testing.T) {
	root := "../.."
	settings := regexp.MustCompile(`Settings\s*(?:>|&gt;)\s*\**([A-Za-z]+)`)
	gone := regexp.MustCompile(`(?i)stop automatic cleanup|\bthe (?:Cleanup|Workflow) (?:page|tab)\b`)
	e := filepath.WalkDir(root, func(name string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, _ := filepath.Rel(root, name)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == ".superpowers" {
				return filepath.SkipDir
			}
			return nil
		}
		// The simple-setup design describes the old pages as the problem it
		// solves; this file names them as the things to reject.
		if rel == "docs/design/simple-setup.md" || rel == "internal/architecture/architecture_test.go" {
			return nil
		}
		switch filepath.Ext(name) {
		case ".go", ".html", ".js", ".css", ".md", ".yaml", ".yml", ".sh", ".txt":
		default:
			return nil
		}
		b, e := os.ReadFile(name)
		if e != nil {
			return e
		}
		for i, line := range strings.Split(string(b), "\n") {
			for _, m := range settings.FindAllStringSubmatch(line, -1) {
				if m[1] != "Integrations" && m[1] != "Advanced" {
					t.Errorf("%s:%d: %q names a Settings page that does not exist", rel, i+1, m[0])
				}
			}
			if m := gone.FindString(line); m != "" {
				t.Errorf("%s:%d: %q names a removed page or button", rel, i+1, m)
			}
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
}
