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

const workflowInstructions = `1. In ChatKeeper, turn on Workflow steps below and keep ChatKeeper running: steps run on this computer or server over Socket Mode, so the app-level token (xapp-) is required.
2. Open your Slack app (Your apps > ChatKeeper) > App Manifest, replace it with the manifest below, and Save Changes. It adds the steps, the function_executed event, Interactivity (for the confirmation buttons), function_runtime: remote and org_deploy_enabled: true.
3. If Slack asks, reinstall the app (Install App > Reinstall to Workspace > Allow).
4. In Slack open Tools > Workflows > New workflow > Build Workflow. Choose a start event, for example "When an emoji reaction is used", pick the emoji and channel.
5. Add a ChatKeeper step (search "ChatKeeper" under Steps from apps). Set Message link to the trigger's message link and Person running the workflow to the person who reacted: ChatKeeper sends them a Confirm button before it shares or deletes anything.
6. Chain more steps: every ChatKeeper output (Thread JSON, Thread Markdown, Title, Thread link, Message count, Archive link...) is a variable the next steps can insert, for example Google Sheets "Add a spreadsheet row", "Send a message", or Delete thread from Slack.
7. Publish. React in that channel to test; the workflow's activity shows each step's result.`

const workflowRequirements = `Custom workflow steps need a paid Slack plan (they cannot be developed or used on the Free plan); on Enterprise Grid the app must be installed at the organization level. Steps only run while ChatKeeper is running and connected: Slack waits for a result and a step's token expires after 15 minutes, so run the workflow again if ChatKeeper was offline.
Text outputs are capped at 39,000 bytes so they fit in a Slack message; for longer threads, later messages are left out, Truncated is true, and the Full JSON link (or Save thread file) has everything.
Slack does not tell a step who ran the workflow (the Person input is whatever the workflow's builder chose), and guests can run workflows too. So ChatKeeper never trusts the Person alone: every step sends that person a direct message with a Confirm button and runs only when they click it within 10 minutes and are a member of the thread's channel, public or private. One click also approves that workflow run's other ChatKeeper steps in the same channel for 24 hours; Delete thread from Slack always asks again. Search only returns channels the confirming person is a member of. Waiting confirmations survive a ChatKeeper restart; their step tokens are kept encrypted in the credential store, never in the state folder, and removed once the step finishes.
Delete thread from Slack also keeps every cleanup safety check: cleanup must be on, the thread must already be archived and complete, and the archived root must carry that owner's delete-approval reaction (make the workflow's emoji your delete-approval reaction).`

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

// messageLinkFix is the exact fix for a step without a usable message link.
const messageLinkFix = "In Workflow Builder, edit this step and set Message link to {} Insert a variable > Link to message"

// functionExecuted translates one step run and hands it to the host. It runs
// on a step goroutine, never on the Socket Mode reader.
func (s *Session) functionExecuted(ctx context.Context, raw pluginapi.Message) {
	ev, token, ok := s.parseStep(raw)
	if !ok {
		return
	}
	s.initSteps()
	complete := s.stepCompleter(ev.ExecutionID, token)
	fail := func(message string) {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		complete(c, pluginapi.ActionResult{}, errors.New(message))
	}
	if s.actions == nil {
		fail("Workflow steps are turned off. In ChatKeeper, turn on Run workflow steps in Settings > Integrations.")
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
				fail("The message link is not a Slack message link. " + messageLinkFix)
				return
			}
		}
		if !id(channel, "channel") || !id(ts, "ts") {
			fail(messageLinkFix)
			return
		}
		if root == "" {
			var e error
			// A deleted message has no thread to read; delete only acts on an
			// archived root under this key, so it may proceed unresolved.
			if root, e = s.threadRoot(ctx, channel, ts); e != nil && req.Action == pluginapi.ActionDeleteThread {
				root = ts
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
