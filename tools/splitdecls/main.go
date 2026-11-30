// Command splitdecls moves top-level declarations between files of one Go
// package without changing them, and proves afterwards that nothing changed.
//
//	go run ./tools/splitdecls split tools/splitdecls/v2-scaffold.json
//	go run ./tools/splitdecls compare <git-rev> <package dir>...
//
// split reads a plan (see v2-scaffold.json): for each source file, which
// declarations go to which file of the same directory. A declaration travels
// with the comments above it, byte for byte. Imports are copied from the source
// and the unused ones dropped.
//
// compare prints every top-level declaration whose source text differs between
// a git revision and the working tree, whichever file it lives in now.
//
// A branch written against the old layout is rebased by restoring its version
// of the old file and running split again.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type plan struct {
	// Source is the file to split, relative to the repository root.
	Source string `json:"source"`
	// Default receives every declaration no move names. Empty: the source keeps them.
	Default string `json:"default"`
	// Moves maps a destination file name to the declarations it receives. A
	// function is named "name", a method "Type.name", a grouped const, var or
	// type by its first name.
	Moves map[string][]string `json:"moves"`
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: splitdecls split <plan.json> | compare <rev> <dir>...")
		os.Exit(2)
	}
	var e error
	switch os.Args[1] {
	case "split":
		e = split(os.Args[2])
	case "compare":
		e = compare(os.Args[2], os.Args[3:])
	default:
		e = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}

func declName(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil || len(d.Recv.List) == 0 {
			return d.Name.Name
		}
		t := d.Recv.List[0].Type
		if s, ok := t.(*ast.StarExpr); ok {
			t = s.X
		}
		if g, ok := t.(*ast.IndexExpr); ok {
			t = g.X
		}
		if id, ok := t.(*ast.Ident); ok {
			return id.Name + "." + d.Name.Name
		}
		return d.Name.Name
	case *ast.GenDecl:
		if len(d.Specs) == 0 {
			return ""
		}
		switch s := d.Specs[0].(type) {
		case *ast.TypeSpec:
			return s.Name.Name
		case *ast.ValueSpec:
			return s.Names[0].Name
		}
	}
	return ""
}

type chunk struct {
	name string
	text []byte
}

// chunks cuts a file into its declarations. Each chunk starts where the one
// before ended, so comments stay with the declaration below them.
func chunks(src []byte, fset *token.FileSet, f *ast.File) (head []byte, imports []byte, out []chunk) {
	off := func(p token.Pos) int { return fset.Position(p).Offset }
	lineEnd := func(i int) int {
		for i < len(src) && src[i] != '\n' {
			i++
		}
		if i < len(src) {
			i++
		}
		return i
	}
	prev := lineEnd(off(f.Name.End()))
	head = src[:prev]
	for _, d := range f.Decls {
		end := lineEnd(off(d.End()))
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			imports = append(imports, src[prev:end]...)
			prev = end
			continue
		}
		out = append(out, chunk{declName(d), src[prev:end]})
		prev = end
	}
	if len(out) > 0 {
		out[len(out)-1].text = append(out[len(out)-1].text[:len(out[len(out)-1].text):len(out[len(out)-1].text)], src[prev:]...)
	}
	return head, imports, out
}

var versionSuffix = regexp.MustCompile(`^v[0-9]+$`)

func importName(s *ast.ImportSpec) string {
	if s.Name != nil {
		return s.Name.Name
	}
	p, _ := strconv.Unquote(s.Path.Value)
	base := path.Base(p)
	if versionSuffix.MatchString(base) {
		base = path.Base(path.Dir(p))
	}
	return strings.TrimPrefix(base, "go-")
}

// prune drops imports the file does not use and formats it.
func prune(name string, src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, e := parser.ParseFile(fset, name, src, parser.ParseComments)
	if e != nil {
		return nil, e
	}
	used := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		}
		return true
	})
	type span struct{ from, to int }
	var cut []span
	seen := map[string]bool{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			continue
		}
		for _, s := range g.Specs {
			is := s.(*ast.ImportSpec)
			n := importName(is)
			key := n + " " + is.Path.Value
			if (n == "_" || n == "." || used[n]) && !seen[key] {
				seen[key] = true
				continue
			}
			from := fset.Position(is.Pos()).Offset
			if is.Doc != nil {
				from = fset.Position(is.Doc.Pos()).Offset
			}
			to := fset.Position(is.End()).Offset
			for to < len(src) && src[to] != '\n' {
				to++
			}
			cut = append(cut, span{from, to})
		}
	}
	sort.Slice(cut, func(i, j int) bool { return cut[i].from > cut[j].from })
	for _, c := range cut {
		src = append(src[:c.from:c.from], src[c.to:]...)
	}
	src = regexp.MustCompile(`(?m)^import \(\s*\)\n`).ReplaceAll(src, nil)
	return format.Source(src)
}

func split(planPath string) error {
	raw, e := os.ReadFile(planPath)
	if e != nil {
		return e
	}
	var plans []plan
	if e := json.Unmarshal(raw, &plans); e != nil {
		return e
	}
	for _, p := range plans {
		if _, e := os.Stat(p.Source); os.IsNotExist(e) {
			fmt.Printf("skip %s: already split\n", p.Source)
			continue
		}
		if e := splitOne(p); e != nil {
			return fmt.Errorf("%s: %w", p.Source, e)
		}
	}
	return nil
}

func splitOne(p plan) error {
	src, e := os.ReadFile(p.Source)
	if e != nil {
		return e
	}
	fset := token.NewFileSet()
	f, e := parser.ParseFile(fset, p.Source, src, parser.ParseComments)
	if e != nil {
		return e
	}
	dir, base := filepath.Dir(p.Source), filepath.Base(p.Source)
	def := p.Default
	if def == "" {
		def = base
	}
	dest := map[string]string{}
	for file, names := range p.Moves {
		for _, n := range names {
			if dest[n] != "" {
				return fmt.Errorf("%s is moved twice", n)
			}
			dest[n] = file
		}
	}
	head, imports, parts := chunks(src, fset, f)
	bodies := map[string][]byte{}
	var order []string
	found := map[string]bool{}
	for _, c := range parts {
		to := dest[c.name]
		if to == "" {
			to = def
		}
		found[c.name] = true
		if _, ok := bodies[to]; !ok {
			order = append(order, to)
		}
		bodies[to] = append(bodies[to], c.text...)
	}
	for n := range dest {
		if !found[n] {
			return fmt.Errorf("no declaration named %s", n)
		}
	}
	pkg := []byte("package " + f.Name.Name + "\n")
	for _, to := range order {
		target := filepath.Join(dir, to)
		var out []byte
		existing, e := os.ReadFile(target)
		switch {
		case to == base || to == def && os.IsNotExist(e):
			// The file that continues the source keeps its leading comment.
			out = append(append(append(out, head...), imports...), bodies[to]...)
		case os.IsNotExist(e):
			out = append(append(append(out, pkg...), imports...), bodies[to]...)
		case e != nil:
			return e
		default:
			// Joining a file that already exists: its own text first, untouched.
			efset := token.NewFileSet()
			ef, e := parser.ParseFile(efset, target, existing, parser.ParseComments)
			if e != nil {
				return e
			}
			at := efset.Position(ef.Name.End()).Offset
			for at < len(existing) && existing[at] != '\n' {
				at++
			}
			out = append(out, existing[:at+1]...)
			out = append(out, imports...)
			out = append(out, existing[at+1:]...)
			if !bytes.HasSuffix(out, []byte("\n")) {
				out = append(out, '\n')
			}
			out = append(out, bodies[to]...)
		}
		out, e = prune(target, out)
		if e != nil {
			return fmt.Errorf("%s: %w", to, e)
		}
		if e := os.WriteFile(target, out, 0o644); e != nil {
			return e
		}
		fmt.Printf("%s -> %s\n", p.Source, target)
	}
	if _, kept := bodies[base]; !kept {
		return os.Remove(p.Source)
	}
	return nil
}

// decls returns the source text of every top-level declaration, by name.
func decls(files map[string][]byte) (map[string]string, error) {
	out := map[string]string{}
	for name, src := range files {
		fset := token.NewFileSet()
		f, e := parser.ParseFile(fset, name, src, parser.ParseComments)
		if e != nil {
			return nil, e
		}
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
				continue
			}
			kind := "func"
			if g, ok := d.(*ast.GenDecl); ok {
				kind = g.Tok.String()
			}
			out[kind+" "+declName(d)] = string(src[fset.Position(d.Pos()).Offset:fset.Position(d.End()).Offset])
		}
	}
	return out, nil
}

func compare(rev string, dirs []string) error {
	changed := 0
	for _, dir := range dirs {
		before, after := map[string][]byte{}, map[string][]byte{}
		list, e := exec.Command("git", "ls-tree", "--name-only", rev, dir+"/").Output()
		if e != nil {
			return fmt.Errorf("git ls-tree %s %s: %w", rev, dir, e)
		}
		for _, name := range strings.Fields(string(list)) {
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			src, e := exec.Command("git", "show", rev+":"+name).Output()
			if e != nil {
				return e
			}
			before[name] = src
		}
		now, e := filepath.Glob(filepath.Join(dir, "*.go"))
		if e != nil {
			return e
		}
		for _, name := range now {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			src, e := os.ReadFile(name)
			if e != nil {
				return e
			}
			after[name] = src
		}
		old, e := decls(before)
		if e != nil {
			return e
		}
		cur, e := decls(after)
		if e != nil {
			return e
		}
		var lines []string
		for k, v := range old {
			w, ok := cur[k]
			switch {
			case !ok:
				lines = append(lines, "removed  "+k)
			case v != w:
				lines = append(lines, "changed  "+k)
			}
		}
		for k := range cur {
			if _, ok := old[k]; !ok {
				lines = append(lines, "added    "+k)
			}
		}
		sort.Strings(lines)
		fmt.Printf("%s: %d declarations before, %d after, %d differ\n", dir, len(old), len(cur), len(lines))
		for _, l := range lines {
			fmt.Println("  " + l)
		}
		changed += len(lines)
	}
	fmt.Printf("total: %d\n", changed)
	return nil
}
