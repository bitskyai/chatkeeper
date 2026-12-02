package web

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/internal/app"
	"github.com/bitskyai/chatkeeper/internal/config"
	"github.com/bitskyai/chatkeeper/internal/core"
	"github.com/bitskyai/chatkeeper/internal/search"
	"github.com/bitskyai/chatkeeper/internal/secrets"
	"github.com/bitskyai/chatkeeper/internal/storage"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed static/*
var assets embed.FS
var workspacePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Options struct {
	Home, Config, Mode, Host, SetupCode, LaunchToken, AdminPassword string
	AllowedHosts                                                    []string
	HTTP                                                            *http.Client
	SecureCookies                                                   bool
	Dev                                                             bool
	// Address is the host:port the listener is bound to, when it is known;
	// links back to this ChatKeeper use it instead of the configured one.
	Address string
}
type App struct {
	viewerCache      map[string]*Viewer
	viewerGeneration int
	opts             Options
	db               *sql.DB
	Manager          *app.Manager
	Secrets          *secrets.Store
	ctx              context.Context
	cancel           context.CancelFunc
	maintenanceDone  chan struct{}
	cleanupJobs      sync.WaitGroup
	actionJobs       sync.WaitGroup
	// actionMu guards actionsClosed, set by Close before it waits for
	// actionJobs.
	actionMu      sync.Mutex
	actionsClosed bool
	actionSlots   chan struct{}
	builtin       *builtinRunner
	// epochMu serialises the delete baseline (delete_safety.go).
	epochMu sync.Mutex
	// fresh is what delete_fresh.go remembers, under epochMu.
	fresh freshState
	// schedCache keeps the parsed scheduled runs per workspace (scheduled.go).
	schedMu        sync.Mutex
	schedCache     map[string]*scheduledCache
	installMu      sync.Mutex
	mu, authMu     sync.Mutex
	viewerMu       sync.Mutex
	attempts       map[string]attempts
	launchToken    string
	existingConfig bool
	protocol       http.Handler
	wizards        map[string]*wizard
	reportMu       sync.Mutex
	checks         map[string]*checkState
	labels         labelCache
	// probeMu guards the dashboard probes and the Rules choices.
	probeMu sync.Mutex
	probes  map[string]*probeState
	dirs    map[string]*ruleDirectory
	// rulesMu serialises Rules changes (read, change, validate, write).
	rulesMu sync.Mutex
	// facts is where plugins keep what they learned about a workspace
	// (snapshot_store.go); only plugins read or write it.
	facts pluginapi.FactStore
}
type wizard struct {
	Simple bool
	// factsID names this setup's facts until its workspace is saved; read it
	// through factsWorkspace.
	factsOnce         sync.Once
	factsID           string
	TestStarted       time.Time
	TestPosted        bool
	CredentialVersion uint64
	mu                sync.Mutex
	Platform          string
	Step              int
	Data              pluginapi.SetupState
	Inputs            map[string]json.RawMessage
	Credentials       pluginapi.Credentials
	// Pending holds real tokens whose app lacks permissions: kept so the
	// update panel can list what is missing, never used or saved.
	Pending    pluginapi.Credentials
	References map[string]string
	Workspace  string
	Messages   []string
	Checks     []pluginapi.Check
	Report     *core.CheckReport
	Started    time.Time
}
type field struct {
	Name, Title, Type, Value, Description, Widget string
	Provided, Saved                               bool
	Required, Multiple, Checked                   bool
	Pattern, Minimum, Maximum, Step               string
	Options                                       []pluginapi.Choice
	Examples                                      []string
	Selected                                      map[string]bool
	Groups                                        []optionGroup
	Other                                         string
	HelpKey                                       string
	Help                                          *helpView
}
type card struct {
	ID, Name string
	Ready    bool
}
type workspaceRow struct {
	Platform, Storage, RulesURL                string
	Status                                     status
	Sentence                                   sentenceView
	Problems                                   []problemCard
	Recent                                     []recentRow
	Scheduled                                  []scheduledRunRow
	ID, State, Error, Transport, WorkflowSteps string
	LastCapture                                when
	Paused                                     bool
	Fields                                     []field
	Activity                                   []activityRow
	Waiting                                    *waitingView
	Check                                      *checkView
	Upgrades                                   []pluginapi.Link
	Runs                                       []runRow
	CSRF                                       string
}
type page struct {
	// SignOut says whether the layout shows Sign out; render sets it from
	// showSignOut.
	SignOut                                                      bool
	Simple                                                       bool
	Rule                                                         *simpleRuleView
	Rules                                                        *rulesView
	Connect                                                      *connectView
	Try                                                          *simpleTryView
	Title, Kind, Body, CSRF, Error, Storage, Workspace, Reaction string
	AfterArchive, Platform, DeleteNote                           string
	Step, Steps                                                  int
	CanBack, CanTest, Tested, Locked, Live                       bool
	Skip, ImageOrigins, Transport                                string
	Checks                                                       []pluginapi.Check
	Report                                                       *checkView
	Activity                                                     []activityRow
	Messages                                                     []string
	Links                                                        []pluginapi.Link
	Copy                                                         []copyItem
	BodyParts                                                    []bodyPart
	Agent, Trouble                                               string
	StepID                                                       string
	CredentialSlots                                              []pluginapi.CredentialSlot
	CredentialAvailable                                          map[string]bool
	Fields                                                       []field
	Cards                                                        []card
	Workspaces                                                   []workspaceRow
	Rows                                                         []row
	Managed                                                      bool
	YAML                                                         string
	ConfigPath                                                   string
	Help                                                         []*helpView
	LinkHelp                                                     map[string]*helpView
	Perms                                                        *permCard
	PermCards                                                    []*permCard
	Filter, Text                                                 string
	// CardBody shows the instructions inside the permission card: they
	// name the permission to grant (upgrade pages).
	CardBody bool
}

func NewApp(o Options) (*App, error) {
	if o.Mode == "" {
		if config.Loopback(o.Host) {
			o.Mode = "desktop"
		} else {
			o.Mode = "server"
		}
	}
	if o.Mode != "desktop" && o.Mode != "server" {
		return nil, errors.New("invalid mode")
	}
	if o.Mode == "desktop" && !config.Loopback(o.Host) {
		return nil, errors.New("desktop requires a literal loopback bind")
	}
	if o.Config == "" {
		o.Config = filepath.Join(o.Home, "config.yaml")
	}
	if e := os.MkdirAll(o.Home, 0700); e != nil {
		return nil, e
	}
	if e := config.PrivatePath(o.Home); e != nil {
		return nil, e
	}
	if len(o.AllowedHosts) == 0 {
		o.AllowedHosts = []string{o.Host}
		// localhost reaches a loopback listener and one on every interface.
		if ip := net.ParseIP(o.Host); config.Loopback(o.Host) || ip != nil && ip.IsUnspecified() {
			o.AllowedHosts = append(o.AllowedHosts, "localhost")
		}
	}
	db, e := openState(o.Home)
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{opts: o, db: db, ctx: ctx, cancel: cancel, launchToken: o.LaunchToken, attempts: map[string]attempts{}, wizards: map[string]*wizard{}, checks: map[string]*checkState{}, actionSlots: make(chan struct{}, maxActionJobs), builtin: newBuiltinRunner()}
	if o.Mode == "desktop" {
		_, _ = db.Exec("DELETE FROM sessions; DELETE FROM setup_sessions")
	}
	a.Secrets = &secrets.Store{Home: o.Home, Desktop: o.Mode == "desktop"}
	a.Manager = app.New(ctx, o.Config, a.Secrets, o.HTTP)
	a.facts = newFactStore(db)
	a.Manager.Facts = a.facts
	a.Manager.Search = search.New(o.Home)
	a.Manager.Actions = func(id string) pluginapi.ActionDispatcher { return actionHost{a: a, id: id} }
	a.Manager.StateDir = func(id string) string { return filepath.Join(o.Home, "state", "plugins", fileSafe(id)) }
	a.Manager.Vault = func(id string) pluginapi.Vault { return a.Secrets.Vault(id) }
	a.protocol = a.newProtocol()
	a.Manager.OnArchive = func(wid string, k pluginapi.Key) {
		a.deleteArchived(wid, k)
		a.builtin.enqueue(builtinItem{ws: wid, k: k})
	}
	a.Manager.OnScanned = a.deleteScanned
	a.Manager.OnView = a.deleteView
	a.Manager.OnChannels = a.deleteChannels
	a.Manager.Unbaselined = a.deleteUnbaselined
	a.Manager.OnCapture = func(wid string, k pluginapi.Key) {
		_, _ = a.db.Exec("INSERT OR IGNORE INTO events(workspace,channel,root,at) VALUES(?,?,?,?)", wid, k.Channel, k.RootTS, time.Now().Unix())
	}
	if cfg, e := config.Load(o.Config, false); e == nil {
		a.existingConfig = len(cfg.Workspaces) > 0
	} else if _, err := os.Stat(o.Config); !os.IsNotExist(err) {
		a.existingConfig = true
	}
	if o.AdminPassword != "" {
		if e = a.savePassword(o.AdminPassword); e != nil {
			a.Close()
			return nil, e
		}
		_, _ = db.Exec("DELETE FROM sessions")
	}
	if o.AdminPassword == "" {
		if hash := os.Getenv("CHATKEEPER_ADMIN_PASSWORD_HASH"); hash != "" {
			if !validPasswordHash(hash) {
				a.Close()
				return nil, errors.New("unsupported password hash")
			}
			oldHash, _ := os.ReadFile(filepath.Join(o.Home, "state", "admin.hash"))
			if !equal(hash, string(oldHash)) {
				_, _ = db.Exec("DELETE FROM sessions")
			}
			if e = config.AtomicWrite(filepath.Join(o.Home, "state", "admin.hash"), []byte(hash), 0600); e != nil {
				a.Close()
				return nil, e
			}
		}
	}
	rows, err := db.Query("SELECT workspace,paused FROM workspace_flags")
	if err != nil {
		a.Close()
		return nil, err
	}
	for rows.Next() {
		var id string
		var paused bool
		if rows.Scan(&id, &paused) == nil {
			a.Manager.SetPaused(id, paused)
		}
	}
	_ = rows.Close()
	if _, e = os.Stat(o.Config); e == nil {
		_ = a.Manager.Reload()
	}
	_, _ = a.db.Exec("UPDATE cleanup_runs SET status='interrupted' WHERE status='running'")
	a.maintenanceDone = make(chan struct{})
	go a.maintain()
	a.cleanupJobs.Add(2)
	go func() { defer a.cleanupJobs.Done(); a.scheduleCleanup(a.ctx) }()
	go func() { defer a.cleanupJobs.Done(); a.reconcileBuiltin(); a.runBuiltin(a.ctx) }()
	return a, nil
}
func (a *App) Close() {
	a.cancel()
	if a.maintenanceDone != nil {
		<-a.maintenanceDone
	}
	a.cleanupJobs.Wait()
	a.actionMu.Lock()
	a.actionsClosed = true
	a.actionMu.Unlock()
	a.actionJobs.Wait()
	a.Manager.Close()
	if closer, ok := a.facts.(interface{ Close() error }); ok {
		_ = closer.Close()
	}
	_ = a.db.Close()
}
func (a *App) LaunchURL(base string) string { return base + "/login?token=" + a.launchToken }
func (a *App) Watch(ctx context.Context)    { a.Manager.Watch(ctx) }
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	if r.URL.Path == "/healthz" && (r.Method == "GET" || r.Method == "HEAD") {
		_, _ = fmt.Fprintln(w, "ok")
		return
	}
	if !a.allowedHost(r) {
		http.Error(w, "Host not allowed", http.StatusForbidden)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/help/") {
		serveHelpAsset(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/static/") {
		if r.Method != "GET" && r.Method != "HEAD" {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if a.opts.Dev {
			http.StripPrefix("/static/", http.FileServer(http.Dir("internal/web/static"))).ServeHTTP(w, r)
		} else {
			http.FileServer(http.FS(assets)).ServeHTTP(w, r)
		}
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if to := movedTo(r.URL.Path); to != "" {
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusPermanentRedirect)
		return
	}
	// The folder dialog is asked for by a page, with the session and the CSRF
	// token like every pageAPI endpoint; the launcher's bearer token also
	// reaches it, as it reaches the rest of /api/desktop/.
	if strings.HasPrefix(r.URL.Path, "/api/desktop/") && (r.URL.Path != "/api/desktop/pick-folder" || a.desktopAuthorized(r)) {
		a.desktopAPI(w, r)
		return
	}
	if r.URL.Path == "/threads" || strings.HasPrefix(r.URL.Path, "/threads/") {
		a.threads(w, r)
		return
	}
	if _, page := pageAPI[r.URL.Path]; !page && (strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp") {
		a.readAPI(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/view/") {
		a.savedThread(w, r)
		return
	}

	if r.Method != "GET" && r.Method != "HEAD" {
		protect := http.NewCrossOriginProtection()
		denied := false
		protect.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			denied = true
			http.Error(w, "Cross-origin request denied", http.StatusForbidden)
		}))
		protect.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, r)
		if denied {
			return
		}
		if e := r.ParseForm(); e != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
	}
	switch r.URL.Path {
	case "/bootstrap":
		a.bootstrap(w, r)
		return
	case "/login":
		a.login(w, r)
		return
	}
	id, csrf := a.session(r)
	if id == "" {
		if strings.HasPrefix(r.URL.Path, "/view/") && a.Manager.BearerToken() != "" {
			a.serveViewer(w, r, a.Manager.BearerToken())
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		kind := "login"
		if a.opts.Mode == "server" && !a.adminExists() {
			kind = "welcome"
		}
		a.render(w, page{Title: "Welcome to ChatKeeper", Kind: kind})
		return
	}
	a.refreshCookie(w, r)
	if r.Method != "GET" && r.Method != "HEAD" {
		if !equal(r.FormValue("csrf"), csrf) {
			http.Error(w, "CSRF token required", http.StatusForbidden)
			return
		}
	}
	if r.URL.Path == "/logout" && r.Method == "POST" {
		_, _ = a.db.Exec("DELETE FROM sessions WHERE id=?", id)
		a.mu.Lock()
		a.forgetSetupFacts(a.wizards[id])
		delete(a.wizards, id)
		a.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: a.cookieName(r), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: r.TLS != nil || a.opts.SecureCookies, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/view/") {
		a.serveViewer(w, r, "")
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/legacy/"); ok {
		if rest == "settings/cleanup" || rest == "settings/workflow" || strings.HasPrefix(rest, "cleanup/") {
			redirectToRules(w, r)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	if handler := pageAPI[r.URL.Path]; handler != nil {
		handler(a, w, r)
		return
	}
	switch {
	case r.URL.Path == "/activity":
		a.logsPage(w, r, csrf)
	case r.URL.Path == "/" && r.Method == "GET":
		if len(a.Manager.List()) == 0 && !a.existingConfig {
			a.setup(w, r, id, csrf)
		} else {
			a.dashboard(w, r, csrf, false)
		}
	case r.URL.Path == "/workflow" || strings.HasPrefix(r.URL.Path, "/workflow/"):
		a.rules(w, r, csrf)
	case strings.HasPrefix(r.URL.Path, "/cleanup/"):
		redirectToRules(w, r)
	case strings.HasPrefix(r.URL.Path, "/setup/"):
		a.setup(w, r, id, csrf)
	case strings.HasPrefix(r.URL.Path, "/settings/"):
		a.settings(w, r, csrf)
	default:
		http.NotFound(w, r)
	}
}

// movedTo is where a page that was renamed lives now ("" for any other
// path): Rules is Workflow, Logs is Activity, Search is Saved threads.
func movedTo(path string) string {
	switch {
	case path == "/rules" || strings.HasPrefix(path, "/rules/"):
		return "/workflow" + strings.TrimSuffix(strings.TrimPrefix(path, "/rules"), "/")
	case path == "/logs" || path == "/logs/":
		return "/activity"
	case path == "/search" || path == "/view":
		return "/threads"
	}
	return ""
}

// pageAPI lists the JSON endpoints the pages call. Unlike the read API
// they need the administrator's session and, for a POST, the CSRF token.
// Each handler lives in its owner's file.
var pageAPI = map[string]func(*App, http.ResponseWriter, *http.Request){
	"/api/emoji":               (*App).emojiAPI,
	"/api/people":              (*App).peopleAPI,
	"/api/folders":             (*App).foldersAPI,
	"/api/desktop/pick-folder": (*App).pickFolder,
	"/api/facts/refresh":       (*App).factsRefresh,
	"/api/app-update/check":    (*App).appUpdateCheck,
}

// factsRefresh is POST /api/facts/refresh?workspace=&kind=: a person asked
// to read one kind of fact again now ("Refresh list", "Check again").
func (a *App) factsRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		jsonReply(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	src, known := a.factSourceOf(r, r.FormValue("workspace"))
	kind := pluginapi.FactKind(r.FormValue("kind"))
	if !known || !slices.Contains(pluginapi.FactKinds, kind) {
		jsonReply(w, http.StatusBadRequest, map[string]string{"error": "unknown workspace or kind"})
		return
	}
	if src.reader == nil {
		jsonReply(w, http.StatusConflict, map[string]string{"error": "this platform has nothing to refresh"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	e := src.reader.Refresh(ctx, src.ws, src.env, kind)
	a.forgetFacts(src.ws.ID)
	if e != nil {
		jsonReply(w, http.StatusBadGateway, map[string]any{"ok": false, "problem": pluginapi.Redact(e.Error(), slices.Collect(maps.Values(src.env.Credentials))...)})
		return
	}
	jsonReply(w, http.StatusOK, map[string]any{"ok": true})
}
func (a *App) viewer(token string) *Viewer {
	gen := a.Manager.Generation()
	a.viewerMu.Lock()
	if gen != a.viewerGeneration || a.viewerCache == nil {
		a.viewerCache = map[string]*Viewer{}
		a.viewerGeneration = gen
	}
	if v := a.viewerCache[token]; v != nil {
		a.viewerMu.Unlock()
		return v
	}
	a.viewerMu.Unlock()
	sources := map[string]Source{}
	for _, r := range a.Manager.List() {
		sources[r.Entry.Workspace.ID] = Source{Store: r.Store, Content: r.Entry.Plugin.Content(), Triggers: r.Entry.Workspace.Trigger.Reactions, Platform: r.Entry.Plugin.Manifest().Name, path: r.Entry.Workspace.Storage}
	}
	v := New(sources, token)
	a.viewerMu.Lock()
	defer a.viewerMu.Unlock()
	if a.viewerGeneration != gen {
		return v
	}
	if prior := a.viewerCache[token]; prior != nil {
		return prior
	}
	a.viewerCache[token] = v
	return v
}

// Each response owns its archive handles. Reload can close runtime stores without
// invalidating an in-flight reader or keeping retired runtime handles alive.
func (a *App) serveViewer(w http.ResponseWriter, r *http.Request, token string) {
	v := a.viewer(token)
	sources := make(map[string]Source, len(v.sources))
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	workspace := ""
	if len(parts) >= 2 && parts[0] == "view" {
		workspace = parts[1]
	}
	for id, source := range v.sources {
		if id == workspace && source.path != "" {
			store, err := storage.OpenReader(source.path)
			if err != nil {
				http.Error(w, "archive unavailable", http.StatusServiceUnavailable)
				return
			}
			defer store.Close()
			source.Store = store
		}
		sources[id] = source
	}
	v.serveHTTP(w, r, sources)
}
func (a *App) render(w http.ResponseWriter, p page) {
	p.SignOut = a.showSignOut(p)
	if p.ImageOrigins != "" {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' "+p.ImageOrigins+"; script-src 'self'; style-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	}
	if a.opts.Dev {
		t, e := devPages()
		if e == nil {
			_ = t.ExecuteTemplate(w, "admin", p)
			return
		}
	}
	_ = adminPages.ExecuteTemplate(w, "admin", p)
}
func (a *App) startPage(w http.ResponseWriter, csrf string) {
	p := page{Title: "What would you like to connect?", Kind: "platform", CSRF: csrf, Body: "Keep the threads that matter. Choose a platform to get started.", Managed: !config.Writable(a.opts.Config)}
	for _, plugin := range pluginapi.Plugins() {
		m := plugin.Manifest()
		p.Cards = append(p.Cards, card{ID: m.ID, Name: m.Name, Ready: m.APIVersion == pluginapi.APIVersion && len(plugin.SetupFlow()) > 0})
	}
	a.render(w, p)
}
func schemaFields(raw json.RawMessage) []field {
	var s struct {
		Properties map[string]struct {
			Type, Title, Description, Pattern string
			Minimum, Maximum                  *float64
			Items                             struct{ Enum []string }
			Default                           any
			Enum                              []string
			Examples                          []string
			Secret                            bool   `json:"x-secret"`
			Widget                            string `json:"x-widget"`
			Help                              string `json:"x-help"`
		}
		Required []string
	}
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	keys := []string{}
	for k := range s.Properties {
		keys = append(keys, k)
	}
	required := map[string]bool{}
	for _, k := range s.Required {
		required[k] = true
	}
	sort.Slice(keys, func(i, j int) bool {
		if required[keys[i]] != required[keys[j]] {
			return required[keys[i]]
		}
		return keys[i] < keys[j]
	})
	out := []field{}
	for _, k := range keys {
		v := s.Properties[k]
		f := field{Name: k, Title: v.Title, Type: "text", Description: v.Description, Widget: v.Widget, Examples: v.Examples, Pattern: v.Pattern, Step: "any", HelpKey: v.Help}
		if v.Minimum != nil {
			f.Minimum = strconv.FormatFloat(*v.Minimum, 'f', -1, 64)
		}
		if v.Maximum != nil {
			f.Maximum = strconv.FormatFloat(*v.Maximum, 'f', -1, 64)
		}
		if f.Title == "" {
			f.Title = strings.ReplaceAll(k, "_", " ")
		}
		if v.Default != nil {
			f.Value = fmt.Sprint(v.Default)
		}
		switch v.Type {
		case "integer", "number":
			f.Type = "number"
			if v.Type == "integer" {
				f.Step = "1"
			}
		case "boolean":
			f.Type = "checkbox"
			f.Checked = v.Default == true
		case "array":
			f.Multiple = true
			f.Type = "textarea"
			v.Enum = v.Items.Enum
			if def, ok := v.Default.([]any); ok {
				values := []string{}
				for _, x := range def {
					values = append(values, fmt.Sprint(x))
				}
				f.Value = strings.Join(values, "\n")
			}
		}
		if v.Secret {
			f.Type = "password"
			f.Value = ""
		}
		for _, req := range s.Required {
			if req == k {
				f.Required = true
			}
		}
		for _, choice := range v.Enum {
			f.Options = append(f.Options, pluginapi.Choice{ID: choice, Label: choice})
		}
		out = append(out, f)
	}
	return out
}
func formInput(r *http.Request, raw json.RawMessage) (json.RawMessage, pluginapi.Credentials) {
	fields := schemaFields(raw)
	m := map[string]any{}
	creds := pluginapi.Credentials{}
	for _, f := range fields {
		v := r.FormValue(f.Name)
		if f.Type == "password" {
			creds[f.Name] = v
			continue
		}
		if f.Multiple {
			values := []string{}
			for _, raw := range r.Form[f.Name] {
				for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
					if value := strings.TrimSpace(line); value != "" {
						values = append(values, value)
					}
				}
			}
			m[f.Name] = values
		} else if f.Type == "checkbox" {
			m[f.Name] = v != ""
		} else if f.Type == "number" {
			n, _ := strconv.ParseFloat(v, 64)
			m[f.Name] = n
		} else {
			m[f.Name] = v
		}
	}
	b, _ := json.Marshal(m)
	return b, creds
}
func (wiz *wizard) merge(data json.RawMessage) error {
	if len(data) == 0 {
		return nil
	}
	for _, secret := range wiz.Credentials {
		if secret != "" && strings.Contains(string(data), secret) {
			return errors.New("unsafe setup result")
		}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return errors.New("invalid setup result")
	}
	for k, v := range fields {
		key := strings.ToLower(k)
		if strings.Contains(key, "token") || strings.Contains(key, "password") || strings.Contains(key, "secret") {
			continue
		}
		wiz.Data[k] = v
	}
	return nil
}

// persist stores diagnostic progress only. Wizards and credentials remain in memory;
// setup cannot resume after restart. Rows expire with the corresponding session.
func (a *App) persist(id string, z *wizard) {
	data, _ := json.Marshal(z.Data)
	_, _ = a.db.Exec("INSERT OR REPLACE INTO setup_sessions(id,platform,step,data,expires) VALUES(?,?,?,?,?)", id, z.Platform, z.Step, string(data), time.Now().Add(time.Hour).Unix())
}
func (a *App) setup(w http.ResponseWriter, r *http.Request, id, csrf string) {
	if r.URL.Path == "/" && r.Method == "GET" {
		// The logo and Dashboard links lead here; they resume a setup in
		// progress instead of discarding its pasted tokens. Start over is /setup/.
		a.mu.Lock()
		z := a.wizards[id]
		a.mu.Unlock()
		if z != nil && time.Since(z.Started) <= time.Hour {
			http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
			return
		}
	}
	if (r.URL.Path == "/setup/" || r.URL.Path == "/") && r.Method == "GET" {
		var available []pluginapi.Plugin
		for _, p := range pluginapi.Plugins() {
			if p.Manifest().APIVersion == pluginapi.APIVersion && len(p.SetupFlow()) > 0 {
				available = append(available, p)
			}
		}
		if len(available) != 1 {
			a.startPage(w, csrf)
			return
		}
		if r.Form == nil {
			r.Form = url.Values{}
		}
		r.Form.Set("platform", available[0].Manifest().ID)
		r.URL.Path = "/setup/start"
		r.Method = "POST"
	}
	if r.URL.Path == "/setup/start" && r.Method == "POST" {
		p, ok := pluginapi.Lookup(r.FormValue("platform"))
		if !ok || len(p.SetupFlow()) == 0 {
			http.Error(w, "Platform unavailable", http.StatusBadRequest)
			return
		}
		z := &wizard{Platform: p.Manifest().ID, Data: pluginapi.SetupState{}, Credentials: pluginapi.Credentials{}, Started: time.Now()}
		_, z.Simple = p.(pluginapi.SimpleSetup)
		z.References = map[string]string{}
		var cs struct {
			Properties map[string]struct {
				Env string `json:"x-env-default"`
			}
		}
		_ = json.Unmarshal(p.CredentialSchema(), &cs)
		for k, prop := range cs.Properties {
			if v := os.Getenv(prop.Env); v != "" {
				z.Credentials[k] = v
				z.References[k] = prop.Env
			}
		}
		a.persist(id, z)
		a.mu.Lock()
		a.wizards[id] = z
		a.mu.Unlock()
		http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
		return
	}
	a.mu.Lock()
	z := a.wizards[id]
	a.mu.Unlock()
	if z == nil {
		http.Redirect(w, r, "/setup/", http.StatusSeeOther)
		return
	}
	if !z.mu.TryLock() {
		http.Error(w, "Setup request already in progress", http.StatusConflict)
		return
	}
	defer z.mu.Unlock()
	if time.Since(z.Started) > time.Hour {
		a.mu.Lock()
		if a.wizards[id] == z {
			delete(a.wizards, id)
		}
		a.mu.Unlock()
		a.forgetSetupFacts(z)
		_, _ = a.db.Exec("DELETE FROM setup_sessions WHERE id=?", id)
		http.Error(w, "Setup expired. Start again.", http.StatusGone)
		return
	}
	p, ok := pluginapi.Lookup(z.Platform)
	if !ok {
		http.Error(w, "Platform unavailable", http.StatusBadRequest)
		return
	}
	if r.URL.Path == "/setup/paste" {
		a.setupPaste(w, r, z, p)
		return
	}
	steps := wizardSteps(p)
	if z.Simple && len(steps) > 1 {
		steps = steps[:1]
	}
	if z.Simple && z.Step > 0 {
		if a.simpleSetup(w, r, id, csrf, z, p) {
			return
		}
	}
	runHook := func(hook func(context.Context, pluginapi.SetupState, json.RawMessage, pluginapi.Env) (pluginapi.StepResult, error), input json.RawMessage) (pluginapi.StepResult, error) {
		// A timed-out, noncooperative plugin must not retain mutable wizard maps.
		state := pluginapi.SetupState{}
		for k, v := range z.Data {
			state[k] = append(json.RawMessage(nil), v...)
		}
		env := pluginapi.Env{Credentials: maps.Clone(z.Credentials), HTTP: a.opts.HTTP}
		timeout := 30 * time.Second
		if z.Step < len(steps) && len(steps[z.Step].CredentialSlots) > 0 {
			timeout = 3 * time.Second
		}
		return core.Call(r.Context(), timeout, func(ctx context.Context) (pluginapi.StepResult, error) { return hook(ctx, state, input, env) })
	}
	if r.URL.Path == "/setup/back" && r.Method == "POST" {
		// Back keeps entered values and server-side secrets; it only moves the cursor.
		if z.Step > 0 && z.Step <= len(steps)+1 {
			z.Step--
		}
		z.Messages, z.Checks = nil, nil
		a.persist(id, z)
		http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
		return
	}
	if r.URL.Path == "/setup/check" && r.Method == "POST" && z.Step > len(steps) {
		a.checkNow(r.Context(), z)
		http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
		return
	}
	if r.URL.Path == "/setup/finish" && r.Method == "POST" {
		a.mu.Lock()
		if a.wizards[id] == z {
			delete(a.wizards, id)
		}
		a.mu.Unlock()
		a.forgetSetupFacts(z)
		_, _ = a.db.Exec("DELETE FROM setup_sessions WHERE id=?", id)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if r.URL.Path != "/setup/step" {
		http.NotFound(w, r)
		return
	}
	if z.Step < len(steps) {
		step := steps[z.Step]
		result := pluginapi.StepResult{OK: true}
		var e error
		tested := false
		if r.Method == "POST" && r.FormValue("action") == "credential" && len(step.CredentialSlots) > 0 {
			a.checkPastedCredentials(w, r, z, step)

			return
		}
		if r.Method == "POST" {
			input, creds := formInput(r, step.Schema)
			action := r.FormValue("action")
			for k, v := range creds {
				// A blank secret keeps the saved value; the skip action clears it.
				if z.References[k] == "" && v != "" {
					z.Credentials[k] = v
				}
			}
			if z.Inputs == nil {
				z.Inputs = map[string]json.RawMessage{}
			}
			z.Inputs[step.ID] = input
			switch {
			case action == "skip" && step.Skip != "":
				for k := range creds {
					if z.References[k] == "" {
						delete(z.Credentials, k)
					}
				}
				z.Step++
				z.Messages, z.Checks = nil, nil
				if step.SkipNote != "" {
					z.Messages = []string{step.SkipNote}
				}
				a.persist(id, z)
				http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
				return
			case action == "test" && step.Test != nil:
				tested = true
				result, e = runHook(step.Test, input)
			case step.Run != nil:
				result, e = runHook(step.Run, input)
			}
			if z.Simple {
				result = simpleConnectionResult(result)
			}
			if !tested && e == nil && result.OK {
				e = z.merge(result.Data)
				if e == nil {
					z.Step++
					// The next page shows only this step's one-line summary; its
					// itemized checks belong to the step that ran them.
					z.Messages = result.Messages
					z.Checks = nil
					a.persist(id, z)
					http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
					return
				}
			}
		}
		var prepared pluginapi.StepResult
		var prepareErr error
		if step.Prepare != nil {
			prepared, prepareErr = core.Call(r.Context(), 30*time.Second, func(ctx context.Context) (pluginapi.StepResult, error) {
				state := pluginapi.SetupState{}
				for k, v := range z.Data {
					state[k] = append(json.RawMessage(nil), v...)
				}
				return step.Prepare(ctx, state, pluginapi.Env{Credentials: maps.Clone(z.Credentials), HTTP: a.opts.HTTP})
			})
		} else if r.Method == "GET" && step.Kind == "choose" && step.Run != nil {
			prepared, prepareErr = runHook(step.Run, nil)
		}
		if e == nil {
			e = prepareErr
		}
		parts, copies := stepBody(step.Body, step.Copy)
		pg := page{Simple: z.Simple, Title: step.Title, Kind: "step", Body: step.Body, BodyParts: parts, CSRF: csrf, Step: z.Step + 1, Steps: len(steps) + 2, Links: mergeLinks(step.Links, prepared.Links, result.Links), Copy: copies, Fields: schemaFields(step.Schema), CanBack: z.Step > 0, Skip: step.Skip, CanTest: step.Test != nil, CredentialSlots: step.CredentialSlots}
		if z.Simple {
			pg.Steps = 3
			pg.Trouble = step.Trouble
		}
		pg.CredentialAvailable = map[string]bool{}
		for _, slot := range step.CredentialSlots {
			pg.CredentialAvailable[slot.Key] = z.Credentials[slot.Key] != ""
		}
		if r.Method == "GET" {
			pg.Messages = append(pg.Messages, z.Messages...)
		}
		if agent, ok := p.(pluginapi.AgentSetup); ok && z.Step == 0 {
			pg.Agent = agent.AgentPrompt()
		}
		help := newHelper(p)
		help.decorate(&pg, step.Help)
		if z.Step == 0 {
			if pg.Perms = help.permissions(p); pg.Perms != nil {
				pg.Perms.Open = len(step.CredentialSlots) == 0
				pg.Perms.Simple = z.Simple
				if z.Simple {
					pg.Perms.Open = false
				}
			}
		}
		pg.Messages = append(pg.Messages, prepared.Messages...)
		pg.Messages = append(pg.Messages, result.Messages...)
		if r.Method == "POST" {
			if !z.Simple {
				pg.Checks = result.Checks
			}
			pg.Tested = tested
		}
		if e != nil {
			pg.Error = "Connection check failed. Please retry."
		}
		for k, msg := range result.FieldErrors {
			pg.Messages = append(pg.Messages, k+": "+msg)
		}
		choices := result.Choices
		if len(choices) == 0 {
			choices = prepared.Choices
		}
		var saved map[string]any
		_ = json.Unmarshal(z.Inputs[step.ID], &saved)
		for i := range pg.Fields {
			f := &pg.Fields[i]
			if z.References[f.Name] != "" {
				f.Provided = true
				f.Description = "Provided by environment"
			} else if f.Type == "password" && z.Credentials[f.Name] != "" {
				f.Saved = true
			}
			if f.Widget == "channel-picker" || f.Widget == "reaction-picker" {
				f.Options = choices
			}
			prefill(f, saved)
			if f.Widget == "reaction-picker" {
				pickerGroups(f)
				pg.ImageOrigins = imageOrigins(f.Options)
			}
		}
		a.redactPage(&pg, z.Credentials)
		a.render(w, pg)
		return
	}
	if z.Step == len(steps) {
		a.storageStep(w, r, id, csrf, z, p)
		return
	}
	a.live(w, r, csrf, z)
}

// prefill restores a step's previous non-secret input after Back or a failed check.
func prefill(f *field, saved map[string]any) {
	f.Selected = map[string]bool{}
	value, has := saved[f.Name]
	if !has {
		if f.Multiple {
			for _, v := range strings.Split(f.Value, "\n") {
				if v != "" {
					f.Selected[v] = true
				}
			}
		}
		return
	}
	switch v := value.(type) {
	case []any:
		lines := []string{}
		for _, x := range v {
			s := fmt.Sprint(x)
			f.Selected[s] = true
			lines = append(lines, s)
		}
		f.Value = strings.Join(lines, "\n")
	case bool:
		f.Checked = v
	case float64:
		f.Value = strconv.FormatFloat(v, 'f', -1, 64)
	case string:
		if f.Type != "password" {
			f.Value = v
		}
	}
}

type optionGroup struct {
	Name, Glyph string
	Options     []pluginapi.Choice
}

// pickerGroups groups picker options by category and moves typed names that are
// not listed into the free-text value.
func pickerGroups(f *field) {
	index := map[string]int{}
	known := map[string]bool{}
	for _, o := range f.Options {
		known[o.ID] = true
		name := o.Group
		if name == "" {
			name = "Other"
		}
		i, ok := index[name]
		if !ok {
			i = len(f.Groups)
			index[name] = i
			glyph := o.Glyph
			if o.Image != "" || name == "Custom" {
				glyph = "★"
			}
			f.Groups = append(f.Groups, optionGroup{Name: name, Glyph: glyph})
		}
		f.Groups[i].Options = append(f.Groups[i].Options, o)
	}
	// Free-text entries may hold several comma separated names.
	other := []string{}
	f.Selected = map[string]bool{}
	for _, name := range strings.FieldsFunc(f.Value, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' }) {
		name = strings.Trim(name, ":")
		if name == "" || f.Selected[name] {
			continue
		}
		f.Selected[name] = true
		if !known[name] {
			other = append(other, name)
		}
	}
	f.Other = strings.Join(other, ", ")
}

// imageOrigins allows only HTTPS image origins named by the plugin's choices.
func imageOrigins(choices []pluginapi.Choice) string {
	seen := map[string]bool{}
	out := []string{}
	for _, c := range choices {
		if c.Image == "" {
			continue
		}
		u, e := url.Parse(c.Image)
		if e != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || strings.ContainsAny(u.Host, " ;'\"") {
			continue
		}
		origin := "https://" + u.Host
		if !seen[origin] {
			seen[origin] = true
			out = append(out, origin)
		}
	}
	return strings.Join(out, " ")
}
func (a *App) redactPage(p *page, creds pluginapi.Credentials) {
	for _, secret := range creds {
		if secret == "" {
			continue
		}
		// Diagnostics contain source-supplied workspace and user labels too.
		for i := range p.Checks {
			p.Checks[i].Label = strings.ReplaceAll(p.Checks[i].Label, secret, "[redacted]")
			p.Checks[i].Detail = strings.ReplaceAll(p.Checks[i].Detail, secret, "[redacted]")
		}
		p.Body = strings.ReplaceAll(p.Body, secret, "[redacted]")
		p.Error = strings.ReplaceAll(p.Error, secret, "[redacted]")
		for i := range p.Messages {
			p.Messages[i] = strings.ReplaceAll(p.Messages[i], secret, "[redacted]")
		}
	}
}
func confined(root, path string) bool {
	base, e := filepath.Abs(root)
	if e != nil {
		return false
	}
	target, e := filepath.Abs(path)
	if e != nil {
		return false
	}
	rel, e := filepath.Rel(base, target)
	if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	current := base
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		st, e := os.Lstat(current)
		if e == nil && st.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if e != nil && !os.IsNotExist(e) {
			return false
		}
	}
	return true
}
func (a *App) storageStep(w http.ResponseWriter, r *http.Request, id, csrf string, z *wizard, p pluginapi.Plugin) {
	wid := r.FormValue("workspace")
	if wid == "" {
		wid = "workspace"
	}
	// Once this wizard has saved a workspace its name is fixed: a different
	// name after Back would save a second workspace with the same credentials.
	locked := z.Workspace != ""
	if locked {
		wid = z.Workspace
	}
	root := StorageRoot(a.opts.Home, a.opts.Mode)
	storagePath := r.FormValue("storage")
	if storagePath == "" {
		storagePath = filepath.Join(root, wid)
	}
	if r.Method == "GET" && locked {
		for _, running := range a.Manager.List() {
			if running.Entry.Workspace.ID == z.Workspace {
				wid, storagePath = z.Workspace, running.Entry.Workspace.Storage
			}
		}
	}
	pg := page{Title: "Where should we save your threads?", Kind: "storage", CSRF: csrf, Storage: storagePath, Workspace: wid, Managed: !config.Writable(a.opts.Config), CanBack: true, Locked: locked, Platform: p.Manifest().Name, AfterArchive: AfterArchiveDelete}
	if z.Credentials["cleanup_token"] == "" {
		// Nothing can be deleted without the user's own token: archive only.
		pg.AfterArchive, pg.DeleteNote = AfterArchiveKeep, "Without your own token ChatKeeper saves threads but can't delete them."
	}
	if r.Method == "POST" {
		// An older form without the choice keeps threads in the source.
		pg.AfterArchive = AfterArchiveKeep
		if r.FormValue("after_archive") == AfterArchiveDelete && z.Credentials["cleanup_token"] != "" {
			pg.AfterArchive = AfterArchiveDelete
		}
		exists := false
		for _, running := range a.Manager.List() {
			if running.Entry.Workspace.ID == wid && wid != z.Workspace {
				exists = true
			}
		}
		if exists {
			pg.Error = "This workspace name is already in use. Choose a different name."
		} else if !workspacePattern.MatchString(wid) {
			pg.Error = "Use lowercase letters, numbers, underscores or hyphens for the workspace name."
		} else if a.opts.Mode == "server" && !confined(root, storagePath) {
			pg.Error = "Choose a folder inside the server data root."
		} else {
			draft := Draft{ID: wid, Storage: storagePath, Data: z.Data, Credentials: z.Credentials, References: z.References}
			entry, e := BuildEntry(r.Context(), p, draft)
			if e == nil {
				e = applyInstallDefaults(r.Context(), p, entry, z.Credentials, a.opts.HTTP, pg.AfterArchive)
				if errors.Is(e, errDeleteNeedsAccess) {
					pg.AfterArchive = AfterArchiveKeep
					pg.DeleteNote = "Your token could not be verified, so threads are saved and stay in " + pg.Platform + "."
					e = applyInstallDefaults(r.Context(), p, entry, z.Credentials, a.opts.HTTP, pg.AfterArchive)
				}
			}
			if e != nil {
				pg.Error = "Workspace settings are invalid. Restart setup and validate the connection."
			} else {
				yamlBytes, _ := json.MarshalIndent(entry, "", "  ")
				pg.YAML = string(yamlBytes)
				if pg.Managed {
					pg.Error = "Configuration is managed. Apply this workspace in your YAML configuration; credentials must be supplied separately."
				} else {
					e := SaveEntry(a.opts.Config, a.Secrets, p, draft, entry)
					if e == nil {
						e = a.Manager.Reload()
					}
					if e != nil {
						pg.Error = "Could not save workspace. Check configuration, folder permissions and credential sources."
					} else {
						// Credentials stay in memory until Finish or expiry so Back can
						// revisit earlier steps; they are never rendered.
						z.Workspace = wid
						z.Report = nil
						z.Step++
						z.Started = time.Now()
						a.persist(id, z)
						http.Redirect(w, r, "/setup/step", http.StatusSeeOther)
						return
					}
				}
			}
		}
	}
	a.render(w, pg)
}
func validateAndWrite(configPath string, store *secrets.Store, id string, entry map[string]any) error {
	return config.UpdateValidated(configPath, id, entry, func(path string) error {
		var resolveErr error
		_, err := config.LoadWithResolver(path, true, func(k string) string {
			v, _, e := store.Get(k)
			if e != nil {
				resolveErr = e
			}
			return v
		})
		if resolveErr != nil {
			return resolveErr
		}
		return err
	})
}
func (a *App) archiveRows(workspace string) []row {
	rows := []row{}
	for _, r := range a.Manager.List() {
		wid := r.Entry.Workspace.ID
		if workspace != "" && wid != workspace {
			continue
		}
		store, e := storage.Open(r.Entry.Workspace.Storage)
		if e != nil {
			continue
		}
		keys, e := store.Keys(a.ctx)
		if e != nil {
			_ = store.Close()
			continue
		}
		for _, k := range keys {
			snap, err := store.Read(a.ctx, k)
			if err != nil {
				continue
			}
			label := a.threadLabel(a.ctx, r, k)
			if snap != nil && snap.CleanupStatus != "" {
				label += " · deleted from " + r.Entry.Plugin.Manifest().Name
			}
			rows = append(rows, row{URL: viewURL(wid, k), Label: label})
		}
		_ = store.Close()
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].URL > rows[j].URL })
	if len(rows) > 30 {
		rows = rows[:30]
	}
	return rows
}
func (a *App) live(w http.ResponseWriter, r *http.Request, csrf string, z *wizard) {
	reaction := "your chosen reaction"
	var trigger struct{ Reactions []string }
	if json.Unmarshal(z.Data["trigger"], &trigger) == nil && len(trigger.Reactions) > 0 {
		reaction = strings.Join(trigger.Reactions, ": or :")
	}
	var eventCount int
	_ = a.db.QueryRow("SELECT count(*) FROM events WHERE workspace=? AND at>=?", z.Workspace, z.Started.Unix()).Scan(&eventCount)
	pg := page{Title: "Try your first archive", Kind: "live", CSRF: csrf, Workspace: z.Workspace, Reaction: reaction, Rows: a.archiveRows(z.Workspace), CanBack: true}
	if z.Report != nil {
		pg.Report = a.newCheckView(r.Context(), nil, z.Report, false, time.Time{})
	}
	if eventCount == 0 {
		pg.Rows = nil
	}
	if len(pg.Rows) > 0 {
		pg.Title = "Your first thread is saved!"
	}
	for _, running := range a.Manager.List() {
		if running.Entry.Workspace.ID != z.Workspace {
			continue
		}
		pg.Transport = transportLabel(running)
		pg.Live = running.Runtime.Health().Realtime
		list := running.Runtime.Activity()
		if len(list) > 8 {
			list = list[:8]
		}
		pg.Activity = activityRows(list, time.Now())
		if pg.Report != nil {
			pg.Report = a.newCheckView(r.Context(), running, z.Report, false, time.Time{})
		}
	}
	if time.Since(z.Started) > 2*time.Minute && len(pg.Rows) == 0 && z.Report == nil {
		pg.Messages = []string{"Still waiting? Click Check now to see exactly what ChatKeeper sees in your channels. You can finish now and test later."}
	}
	a.render(w, pg)
}

// checkNow runs a diagnostic full scan for the wizard's workspace.
func (a *App) checkNow(ctx context.Context, z *wizard) {
	for _, running := range a.Manager.List() {
		if running.Entry.Workspace.ID == z.Workspace {
			ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			report := a.Manager.CheckNow(ctx, z.Workspace)
			cancel()
			z.Report = &report
			return
		}
	}
	z.Report = &core.CheckReport{Workspace: z.Workspace, Error: "This workspace is not running. Check Settings for errors.", Hints: []string{"This workspace is not running. Check Settings for errors."}}
}

func transportLabel(running *app.Running) string {
	health := running.Runtime.Health()
	switch {
	case running.Suspended:
		return "Paused for cleanup"
	case running.Paused:
		return "Paused"
	case health.State == "starting" || health.State == "":
		return "Starting…"
	case health.Realtime && health.RealtimeConnected:
		return "Live events connected · backup check every " + pollInterval(running)
	case health.Realtime:
		return "Live events connecting · backup check every " + pollInterval(running)
	default:
		return "Polling only · checks every " + pollInterval(running)
	}
}
func pollInterval(running *app.Running) string {
	d := running.Entry.Workspace.PollInterval
	if d <= 0 {
		d = 120 * time.Second
	}
	return core.Every(d)
}

func (a *App) maintain() {
	defer close(a.maintenanceDone)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
			a.purgeExpired()
		}
	}
}
func (a *App) purgeExpired() {
	_, _ = a.db.Exec("DELETE FROM sessions WHERE expires<=unixepoch(); DELETE FROM setup_sessions WHERE expires<=unixepoch() OR id NOT IN (SELECT id FROM sessions); DELETE FROM events WHERE at<unixepoch()-604800")
	a.mu.Lock()
	snapshot := make(map[string]*wizard, len(a.wizards))
	for id, z := range a.wizards {
		snapshot[id] = z
	}
	a.mu.Unlock()
	for id, z := range snapshot {
		if !z.mu.TryLock() {
			continue
		}
		var exists int
		expired := time.Since(z.Started) > time.Hour || a.db.QueryRow("SELECT 1 FROM sessions WHERE id=? AND expires>unixepoch()", id).Scan(&exists) != nil
		z.mu.Unlock()
		if expired {
			a.mu.Lock()
			if a.wizards[id] == z {
				delete(a.wizards, id)
			}
			a.mu.Unlock()
			a.forgetSetupFacts(z)
		}
	}
}
