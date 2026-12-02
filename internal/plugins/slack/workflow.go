package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Workflow Builder custom steps. Each pluginapi action is a manifest function
// whose callback_id is the action id; Slack delivers function_executed over
// Socket Mode and the step finishes with functions.completeSuccess or
// functions.completeError (docs/design/slack-workflow-steps.md).

var stepTypes = map[string]string{
	pluginapi.ParamText:    "string",
	pluginapi.ParamLink:    "string",
	pluginapi.ParamChannel: "slack#/types/channel_id",
	pluginapi.ParamMessage: "slack#/types/message_ts",
	pluginapi.ParamUser:    "slack#/types/user_id",
	pluginapi.ParamCount:   "integer",
	pluginapi.ParamFlag:    "boolean",
	pluginapi.ParamUsers:   "array",
}

// stepOutputLimit caps each text output in bytes. Slack documents no limit
// for step strings, so it stays under the largest message Slack keeps
// untruncated (40,000 characters, and a character is at least one byte): any
// output can go straight into "Send a message".
// Longer threads keep their first messages; the full JSON is at export_link.
const stepOutputLimit = 39000

// stepTitle names the step the way Slack users read it.
func stepTitle(a pluginapi.ActionSpec) string {
	if a.ID == pluginapi.ActionDeleteThread {
		return "Delete thread from Slack"
	}
	return a.Title
}

func yamlQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

// stepParams writes a function's parameters the way Slack's app manifest
// takes them: a map from parameter name to its definition, with
// is_required on required ones. The coded-SDK shape ({properties,
// required}) is rejected by apps.manifest.validate ("missing required field:
// type" at .../properties).
func stepParams(b *strings.Builder, key string, params []pluginapi.ActionParam) {
	if len(params) == 0 {
		fmt.Fprintf(b, "    %s: {}\n", key)
		return
	}
	fmt.Fprintf(b, "    %s:\n", key)
	for _, p := range params {
		fmt.Fprintf(b, "      %s:\n        type: %s\n        title: %s\n        description: %s\n", p.Name, stepTypes[p.Type], yamlQuote(p.Title), yamlQuote(p.Description))
		if p.Type == pluginapi.ParamUsers {
			fmt.Fprintf(b, "        items:\n          type: slack#/types/user_id\n")
		}
		if len(p.Choices) > 0 {
			fmt.Fprintf(b, "        enum:\n")
			for _, c := range p.Choices {
				fmt.Fprintf(b, "          - %s\n", yamlQuote(c))
			}
		}
		if p.Required {
			fmt.Fprintf(b, "        is_required: true\n")
		}
	}
}

// WorkflowManifest is AppManifest plus the custom steps. Slack requires
// org_deploy_enabled and function_runtime remote for an app with functions.
func WorkflowManifest(actions []pluginapi.ActionSpec) string {
	m := AppManifest
	m = strings.Replace(m, "      - message.groups\n", "      - message.groups\n      - function_executed\n", 1)
	m = strings.Replace(m, "  org_deploy_enabled: false\n", "  org_deploy_enabled: true\n  function_runtime: remote\n  interactivity:\n    is_enabled: true\n", 1)
	var b strings.Builder
	b.WriteString(m)
	b.WriteString("functions:\n")
	for _, a := range actions {
		fmt.Fprintf(&b, "  %s:\n    title: %s\n    description: %s\n", a.ID, yamlQuote(stepTitle(a)), yamlQuote(a.Description))
		stepParams(&b, "input_parameters", a.Inputs)
		stepParams(&b, "output_parameters", a.Outputs)
	}
	return b.String()
}

// The labels Slack's Workflow Builder shows today (checked live on a paid
// workspace); the help, the card and the step errors all use these.
const (
	labelWorkflowsMenu = "Agents & tools > Workflows > New"
	labelMessageLink   = "Link to the message that was reacted to"
	labelWhoReacted    = "User who reacted to the message"
	labelFinish        = "Finish Up"
)

const workflowInstructions = `1. In ChatKeeper open Settings and find the Slack Workflow Builder card. It says what is still missing: a paid Slack plan, the App-Level Token, or the steps in your Slack app.
2. Click Update the app in Slack. Open App Manifest, add the lines ChatKeeper shows (or replace everything with its version) and click Save Changes. Then Install App > Reinstall to your workspace > Allow.
3. Back in ChatKeeper click "I saved the changes and reinstalled". The card says Almost ready and ChatKeeper starts running steps.
4. In Slack open ` + labelWorkflowsMenu + ` (the builder opens at once). If the ChatKeeper steps are not listed after you reinstalled, reload the Slack tab. Choose a start event, for example "When an emoji reaction is used", and pick the emoji and channel.
5. Add a ChatKeeper step (search "ChatKeeper"). Set Message link to {} Insert a variable > ` + labelMessageLink + `, and Person running the workflow to ` + labelWhoReacted + `.
6. Click ` + labelFinish + `, then Publish, and run it once. ChatKeeper sends the person who reacted a direct message with a Confirm button; the step waits until they click it, and ChatKeeper never shares or deletes anything before that. The first run is ChatKeeper's proof that the steps work: the card says Ready.
7. Chain more steps: every ChatKeeper output (Thread JSON, Thread Markdown, Title, Thread link, Message count, Archive link...) is a variable the next steps can insert.`

const workflowRequirements = `Workflow Builder steps need a paid Slack plan; on Enterprise Grid the app must be installed at the organization level. Steps run on this computer or server, so they only run while ChatKeeper is running and connected: Slack waits for a result and a step's token expires after 15 minutes, so run the workflow again if ChatKeeper was offline.
Text outputs are capped at 39,000 bytes so they fit in a Slack message; for longer threads, later messages are left out, Truncated is true, and the Full JSON link (or Save thread file) has everything.
Slack does not tell a step who ran the workflow (the Person input is whatever the workflow's builder chose), and guests can run workflows too. So ChatKeeper never trusts the Person alone: every step sends that person a direct message with a Confirm button and runs only when they click it within 10 minutes and are a member of the thread's channel, public or private. One click also approves that workflow run's other ChatKeeper steps in the same channel for 24 hours; Delete thread from Slack always asks again. Search only returns channels the confirming person is a member of. Waiting confirmations survive a ChatKeeper restart.
Delete thread from Slack keeps every safety check of the built-in workflow: Delete must be on in Workflow, the thread must already be saved and complete, and the saved first message must carry the reaction of someone who may delete (make the workflow's emoji your workflow's emoji).`

// ActionSetup implements pluginapi.ActionSetup.
func (Plugin) ActionSetup(actions []pluginapi.ActionSpec) pluginapi.ActionGuide {
	steps := append([]pluginapi.ActionSpec{}, actions...)
	for i := range steps {
		steps[i].Title = stepTitle(steps[i])
	}
	return pluginapi.ActionGuide{
		Steps:        steps,
		Title:        "Slack Workflow Builder steps",
		Instructions: workflowInstructions,
		Requirements: workflowRequirements,
		Manifest:     WorkflowManifest(actions),
		Help:         workflowHelp,
		Links: []pluginapi.Link{
			{Label: "What each step takes and gives back", URL: "https://github.com/bitskyai/chatkeeper/blob/main/docs/slack-workflow-steps.md"},
			{Label: "Your Slack apps", URL: "https://api.slack.com/apps"},
			{Label: "Slack: custom workflow steps", URL: "https://docs.slack.dev/workflows/workflow-steps"},
			{Label: "Google Sheets for Workflow Builder", URL: "https://slack.com/apps/A01AWGA48G6-google-sheets-for-workflow-builder"},
			{Label: "Slack Help: build a workflow", URL: "https://slack.com/help/articles/17542172840595-Build-a-workflow--Create-a-workflow-in-Slack"},
		},
	}
}

var permalinkPath = regexp.MustCompile(`^/archives/([CG][A-Z0-9]+)/p([0-9]+)([0-9]{6})$`)

// threadFromLink reads a message permalink. A reply link carries thread_ts.
func threadFromLink(raw string) (channel, ts, root string, ok bool) {
	u, e := url.Parse(strings.Trim(strings.TrimSpace(raw), "<>"))
	if e != nil || u.Scheme != "https" || u.User != nil || !strings.HasSuffix(u.Hostname(), ".slack.com") {
		return "", "", "", false
	}
	m := permalinkPath.FindStringSubmatch(u.Path)
	if m == nil {
		return "", "", "", false
	}
	if t := u.Query().Get("thread_ts"); id(t, "ts") {
		root = t
	}
	return m[1], m[2] + "." + m[3], root, true
}

type stepEvent struct {
	Function struct {
		CallbackID string `json:"callback_id"`
	} `json:"function"`
	Inputs      map[string]any `json:"inputs"`
	ExecutionID string         `json:"function_execution_id"`
	WorkflowRun string         `json:"workflow_execution_id"`
	Token       string         `json:"bot_access_token"`
}

var executionPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const (
	// maxStepJobs bounds step handlers running off the Socket Mode reader.
	maxStepJobs = 8
	// busySenders answer "busy" for steps beyond that, from a queue the
	// reader only appends to, so it never waits on Slack.
	busySenders = 2
	// maxBusyQueue bounds the queue (a few hundred bytes per entry). Slack
	// delivers at most 30,000 events per hour per workspace, far less per
	// minute, so a full queue means Slack itself is unreachable.
	maxBusyQueue = 4096
)

var errStepBusy = errors.New("ChatKeeper is busy; retry the workflow in a minute")

func (s *Session) initSteps() {
	s.stepOnce.Do(func() {
		s.steps = make(chan struct{}, maxStepJobs)
		s.access = newStepAccess(s.client)
	})
}

// goStep runs f on a bounded goroutine; false means the pool is full.
func (s *Session) goStep(f func()) bool {
	s.initSteps()
	select {
	case s.steps <- struct{}{}:
	default:
		return false
	}
	go func() {
		defer func() { <-s.steps }()
		f()
	}()
	return true
}

// busyJob is one acknowledged step that must still be answered.
type busyJob struct {
	complete pluginapi.ActionComplete
}

// busyQueue is drained by busySenders long-lived goroutines shared by every
// session: a completion does not depend on the session that received it.
var busyQueue = struct {
	sync.Mutex
	cond    *sync.Cond
	jobs    []busyJob
	started bool
	dropped int
}{}

// rejectBusy queues completeError("busy") for an acknowledged step. It never
// blocks: the Socket Mode reader calls it.
func rejectBusy(job busyJob) bool {
	q := &busyQueue
	q.Lock()
	defer q.Unlock()
	if !q.started {
		q.cond = sync.NewCond(&q.Mutex)
		q.started = true
		for i := 0; i < busySenders; i++ {
			go busySender()
		}
	}
	if len(q.jobs) >= maxBusyQueue {
		q.dropped++
		return false
	}
	q.jobs = append(q.jobs, job)
	q.cond.Signal()
	return true
}

func busySender() {
	q := &busyQueue
	for {
		q.Lock()
		for len(q.jobs) == 0 {
			q.cond.Wait()
		}
		job := q.jobs[0]
		q.jobs[0] = busyJob{}
		q.jobs = q.jobs[1:]
		q.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		job.complete(ctx, pluginapi.ActionResult{}, errStepBusy)
		cancel()
	}
}

// spawnStep hands a function_executed event off the Socket Mode reader so it
// never blocks on Slack API calls. The envelope is already acknowledged, so
// a step that cannot run now is always answered "busy".
func (s *Session) spawnStep(ctx context.Context, raw pluginapi.Message) {
	base := context.WithoutCancel(ctx)
	if s.goStep(func() { s.functionExecuted(base, raw) }) {
		return
	}
	ev, token, ok := s.parseStep(raw)
	if !ok {
		return
	}
	if !rejectBusy(busyJob{complete: s.stepCompleter(ev.ExecutionID, token)}) && s.client.log != nil {
		s.client.log.Warn("workflow step not answered: Slack unreachable and busy queue full")
	}
}

func (s *Session) parseStep(raw pluginapi.Message) (stepEvent, string, bool) {
	b, _ := json.Marshal(raw)
	var ev stepEvent
	if json.Unmarshal(b, &ev) != nil || !executionPattern.MatchString(ev.ExecutionID) {
		return ev, "", false
	}
	token := s.client.token
	if validToken(ev.Token, "xwfp-") {
		token = ev.Token
	}
	return ev, token, true
}

// messageLinkFix is the exact fix for a step without a usable message link;
// noMessageLink is the whole sentence, shown in Slack and on the card.
const (
	messageLinkFix = "In Slack, edit the step → Message link → {} Insert a variable → " + labelMessageLink + "."
	noMessageLink  = "The step has no message link. " + messageLinkFix
	badMessageLink = "The step's message link is not a Slack message link. " + messageLinkFix
)

// functionExecuted translates one step run and hands it to the host. It runs
// on a step goroutine, never on the Socket Mode reader.
func (s *Session) functionExecuted(ctx context.Context, raw pluginapi.Message) {
	ev, token, ok := s.parseStep(raw)
	if !ok {
		return
	}
	s.initSteps()
	complete := s.stepCompleter(ev.ExecutionID, token)
	run := runtimeKey(s.client.token, s.appToken)
	fail := func(message string) {
		if strings.HasSuffix(message, messageLinkFix) {
			stepFailures.Store(run, stepFailure{text: message, at: time.Now()})
		}
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		complete(c, pluginapi.ActionResult{}, errors.New(message))
	}
	if s.actions == nil {
		fail(pluginapi.StepsOffWords)
		return
	}
	known := false
	for _, a := range pluginapi.Actions() {
		known = known || a.ID == ev.Function.CallbackID
	}
	if !known {
		fail("This step is not supported by this ChatKeeper version; update ChatKeeper.")
		return
	}
	req := pluginapi.ActionRequest{Action: ev.Function.CallbackID, Query: str(ev.Inputs["query"]), Format: str(ev.Inputs["format"]), Folder: str(ev.Inputs["folder"]), Limit: number(ev.Inputs["limit"]), OutputLimit: stepOutputLimit, Access: s.access}
	// The Person input is author-controlled: it only names whom to ask for a
	// confirmation (workflow_confirm.go). It is never VerifiedActor.
	if actor := str(ev.Inputs["user_id"]); actor != "" {
		if !id(actor, "user") {
			fail("The step's person is not a Slack user.")
			return
		}
		req.Actor = actor
	}
	if req.Action != pluginapi.ActionSearchArchive {
		channel, ts, root := str(ev.Inputs["channel_id"]), str(ev.Inputs["message_ts"]), ""
		if link := str(ev.Inputs["message_link"]); link != "" {
			var ok bool
			if channel, ts, root, ok = threadFromLink(link); !ok {
				fail(badMessageLink)
				return
			}
		}
		if !id(channel, "channel") || !id(ts, "ts") {
			fail(noMessageLink)
			return
		}
		// A run with a usable link: the card stops showing the last failure.
		stepFailures.Store(run, stepFailure{at: time.Now()})
		if root == "" {
			var e error
			// A deleted message has no thread to read. A saved thread is kept
			// under its root, so the steps may proceed unresolved: they act
			// only on a root, never on a reply taken for one.
			if root, e = s.threadRoot(ctx, channel, ts); e != nil && (req.Action == pluginapi.ActionDeleteThread || messageGone(e)) {
				root = ts
			} else if e != nil && slackBusy(e) {
				fail("Slack is busy right now, so ChatKeeper could not read that message. Run the workflow again in a minute.")
				return
			} else if e != nil {
				fail("ChatKeeper could not read that message. Invite the app to the channel with /invite @ChatKeeper.")
				return
			}
		}
		req.Thread = pluginapi.Key{Channel: channel, RootTS: root}
	}
	meta := stepMeta{execution: ev.ExecutionID}
	if token != s.client.token {
		meta.token = token
	}
	if executionPattern.MatchString(ev.WorkflowRun) {
		meta.workflow = ev.WorkflowRun
	}
	s.actions.Dispatch(req, s.confirming(req, meta, complete))
}

// messageGone reports that Slack no longer has the message, as opposed to
// not letting the app read it.
func messageGone(e error) bool {
	var api apiError
	if errors.As(e, &api) {
		return api.code == "thread_not_found" || api.code == "message_not_found"
	}
	return errors.Is(e, pluginapi.ErrInvalid)
}

// slackBusy reports a read failure that says nothing about access: Slack
// rate limited it (the client has already waited out what Retry-After the
// step's time allows), it timed out, Slack failed on its side, or Slack could
// not be reached.
func slackBusy(e error) bool {
	var api apiError
	if errors.As(e, &api) {
		switch api.code {
		case "ratelimited", "internal_error", "fatal_error", "service_unavailable", "request_timeout":
			return true
		}
		return false
	}
	return errors.Is(e, errRateLimited) || errors.Is(e, errAPI) || errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled)
}

// stepCompleter reports a step result with the execution's function-scoped
// token. It does not depend on the session: a delete stops the session first.
//
// Slack's functions.completeSuccess/completeError pages list no token type
// ("No scopes required"); workflow tokens are "a subset of bot tokens" that
// expire 15 minutes after issue or when the step completes
// (https://docs.slack.dev/authentication/tokens#workflow). So the workflow
// token is used whenever it is known, and if Slack rejects it as expired or
// of the wrong type the bot token is tried once.
func (s *Session) stepCompleter(execution, token string) pluginapi.ActionComplete {
	client, log, bot := s.client.http, s.client.log, s.client.token
	return func(ctx context.Context, result pluginapi.ActionResult, err error) {
		method, body := "functions.completeSuccess", map[string]any{"function_execution_id": execution}
		if err != nil {
			method = "functions.completeError"
			body["error"] = "ChatKeeper: " + pluginapi.Redact(err.Error(), token, bot)
		} else {
			outputs := result.Outputs
			if outputs == nil {
				outputs = map[string]any{}
			}
			body["outputs"] = outputs
		}
		e := postStep(ctx, client, method, token, body)
		var api apiError
		if e != nil && token != bot && errors.As(e, &api) && tokenRejected[api.code] {
			e = postStep(ctx, client, method, bot, body)
		}
		if e != nil && log != nil {
			log.Warn("workflow step completion failed", "method", method, "error", pluginapi.Redact(e.Error(), token, bot))
		}
	}
}

// tokenRejected are Slack errors that blame the token, not the request.
var tokenRejected = map[string]bool{"invalid_auth": true, "not_authed": true, "token_expired": true, "token_revoked": true, "not_allowed_token_type": true}

func postStep(ctx context.Context, client *http.Client, method, token string, body map[string]any) error {
	return postStepDoc(ctx, client, method, token, body, nil)
}

func postStepDoc(ctx context.Context, client *http.Client, method, token string, body map[string]any, out *map[string]any) error {
	b, e := json.Marshal(body)
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, "POST", "https://slack.com/api/"+method, bytes.NewReader(b))
	if e != nil {
		return errAPI
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "chatkeeper/0.1 (+https://github.com/bitskyai/chatkeeper)")
	res, e := client.Do(req)
	if e != nil {
		return apiErr("%s request failed", method)
	}
	defer res.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(res.Body, maxJSON+1))
	if e != nil || int64(len(raw)) > maxJSON {
		return apiErr("%s response unreadable", method)
	}
	doc, e := parse(raw)
	if e != nil {
		var api apiError
		if errors.As(e, &api) {
			api.method = method
			return api
		}
		return e
	}
	if out != nil {
		*out = doc
	}
	return nil
}

// number reads an integer input, which Slack may send as a number or text.
func number(v any) int {
	switch n := v.(type) {
	case float64:
		if n > 0 && n < 1e6 {
			return int(n)
		}
	case string:
		var i int
		if _, e := fmt.Sscan(n, &i); e == nil && i > 0 && i < 1e6 {
			return i
		}
	}
	return 0
}

// The Workflow Builder card (design 2.6). A paid plan and an App-Level Token
// do not make the steps usable: the Slack app must carry them, and Slack has
// no API that says it does. So ChatKeeper keeps two facts per workspace: that
// the person finished the update panel for the current step list, and that a
// function_executed event arrived since. Slack sends that event only to an
// app whose function is used as a step, so the first one is the proof.

// Card states, in Capability.Key.
const (
	stepsNotAvailable = "not_available"
	stepsPlanUnknown  = "plan_unknown"
	stepsNeedToken    = "needs_token"
	stepsNotConnected = "not_connected"
	stepsAdd          = "add_steps"
	stepsAlmost       = "almost_ready"
	stepsReady        = "ready"
)

// factSteps is where the two facts are kept (Env.Facts). It is not read
// from Slack, so the refresher never touches it.
const factSteps pluginapi.FactKind = "steps"

const stepsVersion = 1

// stepsQuiet is how long "Almost ready" waits for a first run before it
// says what to check.
const stepsQuiet = 10 * time.Minute

type stepsRecord struct {
	// App is the Slack app the facts are about.
	App string `json:"app,omitempty"`
	// Added is the fingerprint of the step list the person added to the
	// app, Lines that list, AddedAt when they said so.
	Added   string    `json:"added,omitempty"`
	Lines   []string  `json:"lines,omitempty"`
	AddedAt time.Time `json:"added_at"`
	// Ran is the fingerprint of the step list a run arrived for, and
	// RanWith a digest naming the tokens it arrived with: new tokens have
	// to show their own first run.
	Ran     string    `json:"ran,omitempty"`
	RanWith string    `json:"ran_with,omitempty"`
	RanAt   time.Time `json:"ran_at,omitempty"`
	// Failure is the last run's message-link problem, in words.
	Failure   string    `json:"failure,omitempty"`
	FailureAt time.Time `json:"failure_at"`
}

type stepFailure struct {
	text string
	at   time.Time
}

var (
	// stepFailures is the last message-link result per running connection.
	stepFailures sync.Map // credential pair -> stepFailure
	stepsMu      sync.Mutex
)

// stepsKey is where a workspace's record is kept. It is not the workspace's
// own id: what is kept under that is dropped whenever a token or the
// channels change, and the app's steps do not change with them.
func stepsKey(ws pluginapi.Workspace) string { return "~steps:" + ws.ID }

// stepsNow is the step list this version of ChatKeeper needs in the app:
// the lines the steps manifest has and the plain one lacks.
var stepsNow = func() []string { return stepLines(AppManifest, WorkflowManifest(pluginapi.Actions())) }

func stepsPrint(lines []string) string { return sha([]byte(strings.Join(lines, "\n"))) }

func init() {
	stepsState = func(ws pluginapi.Workspace, env pluginapi.Env) (added, ran bool) {
		rec, now := stepsOf(ws, env)
		// "Ready" on Home needs the open connection too (design 1.1).
		return rec.Added == now, rec.Ran == now && liveConnected(env)
	}
}

func appOf(ws pluginapi.Workspace) string {
	_, app := stateIDs(settingsState(ws))
	return app
}

func stepsStore(env pluginapi.Env) pluginapi.FactStore {
	if env.Facts != nil {
		return env.Facts
	}
	return ownFacts
}

func saveSteps(ws pluginapi.Workspace, env pluginapi.Env, rec stepsRecord) error {
	if ws.ID == "" {
		return nil
	}
	data, e := json.Marshal(rec)
	if e != nil {
		return e
	}
	return stepsStore(env).Put(pluginapi.FactRecord{Workspace: stepsKey(ws), Kind: factSteps, Version: stepsVersion, Data: data, FetchedAt: time.Now()})
}

// stepsOf is what is known about the workspace's steps, with what the
// running connection saw since folded in, and the current fingerprint.
func stepsOf(ws pluginapi.Workspace, env pluginapi.Env) (stepsRecord, string) {
	lines := stepsNow()
	now := stepsPrint(lines)
	if ws.ID == "" {
		return stepsRecord{}, now
	}
	stepsMu.Lock()
	defer stepsMu.Unlock()
	var rec stepsRecord
	stored, found := stepsStore(env).Get(stepsKey(ws), factSteps)
	changed := false
	if !found || stored.Version != stepsVersion || json.Unmarshal(stored.Data, &rec) != nil {
		rec = stepsRecord{}
	}
	if app := appOf(ws); app != "" && rec.App != "" && rec.App != app {
		// Another Slack app: nothing is known about its steps.
		rec, changed = stepsRecord{}, true
	}
	key := runtimeKey(env.Credentials["bot_token"], env.Credentials["app_token"])
	// A list that differs only in what was taken away needs no update.
	if rec.Added != "" && rec.Added != now && len(changedStepLines(rec.Lines, lines)) == 0 {
		if rec.Ran == rec.Added {
			rec.Ran = now
		}
		rec.Added, rec.Lines, changed = now, lines, true
	}
	// A run proves the steps for the list the person added. With nothing
	// recorded (an app set up by hand before this card) it proves them too.
	with := sha([]byte("steps\x00" + key))
	if rec.Ran != "" && rec.RanWith != with {
		rec.Ran, rec.RanWith, changed = "", "", true
	}
	if v, ok := executedSteps.Load(key); ok {
		if at, ok := v.(time.Time); ok && at.After(rec.RanAt) {
			rec.RanAt, changed = at, true
		}
	}
	if _, ran := executedSteps.Load(key); ran && rec.Ran != now && (rec.Added == now || rec.Added == "") {
		if rec.Added == "" {
			rec.Added, rec.Lines, rec.AddedAt = now, lines, time.Now()
		}
		rec.Ran, rec.RanWith, changed = now, with, true
	}
	if v, ok := stepFailures.Load(key); ok {
		if f := v.(stepFailure); f.at.After(rec.FailureAt) {
			rec.Failure, rec.FailureAt, changed = f.text, f.at, true
		}
	}
	if changed {
		if rec.App == "" {
			rec.App = appOf(ws)
		}
		_ = saveSteps(ws, env, rec)
	}
	return rec, now
}

// changedStepLines are the lines of now that an app holding old lacks: a
// whole step when anything in it changed, single lines elsewhere. With no
// old list it is all of now.
func changedStepLines(old, now []string) []string {
	if len(old) == 0 {
		return now
	}
	blocks := func(lines []string) (plain map[string]bool, steps map[string]string, order []string) {
		plain, steps = map[string]bool{}, map[string]string{}
		name, inSteps := "", false
		for _, l := range lines {
			switch {
			case strings.HasPrefix(l, "# "):
				inSteps, name = false, ""
			case l == "functions:":
				inSteps = true
			case inSteps && strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "   "):
				name = l
				order = append(order, name)
				steps[name] = l + "\n"
			case inSteps && name != "":
				steps[name] += l + "\n"
			default:
				plain[l] = true
			}
		}
		return plain, steps, order
	}
	had, hadSteps, _ := blocks(old)
	_, steps, order := blocks(now)
	var out, pending []string
	inSteps := false
	for _, l := range now {
		switch {
		case strings.HasPrefix(l, "# "):
			pending, inSteps = []string{l}, false
		case l == "functions:":
			inSteps = true
		case inSteps:
		case !had[l]:
			out = append(append(out, pending...), l)
			pending = nil
		}
	}
	said := false
	for _, name := range order {
		if hadSteps[name] == steps[name] {
			continue
		}
		if !said {
			out, said = append(out, "# Under functions, add or replace:"), true
		}
		out = append(out, strings.Split(strings.TrimSuffix(steps[name], "\n"), "\n")...)
	}
	return out
}

// StepsCard is the Workflow Builder card: its state (Key), the one sentence
// and the one fix; the update panel for the states that need the app
// changed; and a note about the last run, when there is one. It reads what
// is stored and never calls Slack.
func (p Plugin) StepsCard(ctx context.Context, ws pluginapi.Workspace, env pluginapi.Env) (card pluginapi.Capability, update pluginapi.AppUpdate, note string) {
	q := url.Values{"workspace": {ws.ID}}
	addApp := "/settings/connect?" + url.Values{"workspace": {ws.ID}, "step": {"app_token"}}.Encode()
	snap := snapshotOf(ws, env)
	plan := snap.plan()
	rec, now := stepsOf(ws, env)
	var read planFact
	switch {
	case !snap.load(pluginapi.FactPlan, &read):
		return pluginapi.Capability{Key: stepsPlanUnknown, State: pluginapi.CapabilityUnknown, Why: "ChatKeeper is still reading your Slack plan. Look again in a moment."}, update, ""
	case plan.State == pluginapi.PlanFree:
		return pluginapi.Capability{Key: stepsNotAvailable, State: pluginapi.CapabilityUnavailable, Why: "Workflow Builder steps need a paid Slack plan. Your workspace is on Free. The built-in workflow does the same job.", FixLabel: "Open Workflow", FixURL: "/workflow?" + q.Encode()}, update, ""
	case plan.State == pluginapi.PlanUnknown && asksForPlan():
		return pluginapi.Capability{Key: stepsPlanUnknown, State: pluginapi.CapabilityUnknown, Why: "ChatKeeper can't see your Slack plan, so it can't tell whether steps will work.", FixLabel: "Update the app in Slack"}, snapshotAppUpdate(ws, env, []string{pluginapi.WantPlan}), ""
	case !validToken(env.Credentials["app_token"], "xapp-"):
		return pluginapi.Capability{Key: stepsNeedToken, State: pluginapi.CapabilityUnavailable, Why: "Workflow Builder steps need the App-Level Token.", FixLabel: "Add it", FixURL: addApp}, update, ""
	case !liveConnected(env):
		return pluginapi.Capability{Key: stepsNotConnected, State: pluginapi.CapabilityUnavailable, Why: "Workflow Builder steps arrive over the live connection to Slack, and it is not open right now. ChatKeeper keeps trying.", FixLabel: "Check the App-Level Token", FixURL: addApp}, update, ""
	}
	want := []string{pluginapi.WantSteps}
	if asksForPlan() {
		want = append(want, pluginapi.WantPlan)
	}
	update = snapshotAppUpdate(ws, env, want)
	if rec.Added != now {
		card = pluginapi.Capability{Key: stepsAdd, State: pluginapi.CapabilityLimited, Why: "Your Slack app doesn't have ChatKeeper's steps yet.", FixLabel: "Update the app in Slack"}
		if rec.Added != "" {
			// Only what this version changed; scope lines stay in front.
			all := stepsNow()
			if n := len(update.Lines) - len(all); n >= 0 {
				update.Lines = append(update.Lines[:n:n], changedStepLines(rec.Lines, all)...)
			}
			card.Why = "This version of ChatKeeper changed its steps. Your Slack app still has the old ones."
		}
		return card, update, ""
	}
	team, _ := stateIDs(settingsState(ws))
	builder := "https://slack.com/help/articles/17542172840595"
	if id(team, "team") {
		builder = "https://app.slack.com/workflow-builder/" + team
	}
	if rec.Failure != "" {
		note = "Last run failed: " + strings.ToLower(rec.Failure[:1]) + rec.Failure[1:]
	}
	if rec.Ran != now {
		if note == "" && time.Since(rec.AddedAt) > stepsQuiet {
			note = "Nothing arrived yet. In Slack, check that the step is from ChatKeeper and the workflow is published."
		}
		return pluginapi.Capability{Key: stepsAlmost, State: pluginapi.CapabilityLimited, Why: "Almost ready. Add a ChatKeeper step to a workflow in Slack and run it once; ChatKeeper will confirm here.", FixLabel: "Open Workflow Builder", FixURL: builder}, update, note
	}
	return pluginapi.Capability{Key: stepsReady, State: pluginapi.CapabilityOK, Why: "Use ChatKeeper as steps inside your own Slack workflows.", FixLabel: "Open Workflow Builder", FixURL: builder}, update, note
}

func settingsState(ws pluginapi.Workspace) pluginapi.SetupState {
	st := pluginapi.SetupState{}
	_ = json.Unmarshal(ws.Settings, &st)
	return st
}

// StepsAdded records that the person finished the update panel: the app now
// carries the current step list. The first run is still to come.
func (Plugin) StepsAdded(_ context.Context, ws pluginapi.Workspace, env pluginapi.Env) error {
	rec, now := stepsOf(ws, env)
	stepsMu.Lock()
	defer stepsMu.Unlock()
	if rec.Added != now {
		rec.Ran = ""
		// A run seen before the update says nothing about the new list.
		executedSteps.Delete(runtimeKey(env.Credentials["bot_token"], env.Credentials["app_token"]))
	}
	rec.App, rec.Added, rec.Lines, rec.AddedAt = appOf(ws), now, stepsNow(), time.Now()
	return saveSteps(ws, env, rec)
}
