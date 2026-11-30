package web

import (
	"embed"
	"html/template"
)

// One template set serves every page. layout.html is the shell and the
// shared widgets; each file under pages/ and partials/ has one owner.
//
//go:embed templates/*.html templates/pages/*.html templates/partials/*.html
var templates embed.FS

var templateGlobs = []string{"templates/*.html", "templates/pages/*.html", "templates/partials/*.html"}

var pages = template.Must(template.New("pages").Funcs(simpleTemplateFuncs()).ParseFS(templates, templateGlobs...))

// adminPages is the same set under the name the page handlers use.
var adminPages = pages

// searchPage is the search form and its results (pages/threads.html).
var searchPage = pages.Lookup("search")

// devPages parses the templates from the working tree, so an edit shows on
// the next request (Options.Dev).
func devPages() (*template.Template, error) {
	t := template.New("pages").Funcs(simpleTemplateFuncs())
	for _, glob := range templateGlobs {
		var e error
		if t, e = t.ParseGlob("internal/web/" + glob); e != nil {
			return nil, e
		}
	}
	return t, nil
}
