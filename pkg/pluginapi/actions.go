package pluginapi

import (
	"context"
	"errors"
	"time"
)

// Actions are platform-neutral operations a plugin may expose as steps in the
// platform's own automation tool (a workflow builder, for example). The host
// owns their behaviour and safety gates; a plugin only translates platform
// inputs into an ActionRequest and reports the ActionResult back.

// Action identifiers.
const (
	ActionExportThread  = "export_thread"
	ActionArchiveThread = "archive_thread"
	ActionDeleteThread  = "delete_thread"
	ActionSearchArchive = "search_archive"
	ActionSaveFile      = "save_thread_file"
)

// Parameter types. A plugin maps each to its platform's closest type.
const (
	ParamText    = "text"    // free text (may hold JSON or Markdown)
	ParamLink    = "link"    // an absolute URL, rendered as text
	ParamChannel = "channel" // a channel identifier
	ParamMessage = "message" // a message identifier inside a channel
	ParamUser    = "user"    // a user identifier
	ParamUsers   = "users"   // a list of user identifiers
	ParamCount   = "count"   // a non-negative integer
	ParamFlag    = "flag"    // true or false
)

// Export formats accepted by ActionExportThread's format input.
const (
	FormatAll      = "all"
	FormatJSON     = "json"
	FormatMarkdown = "markdown"
	FormatText     = "text"
)

// ActionParam is one typed input or output of an action.
type ActionParam struct {
	Name, Title, Description, Type string
	Required                       bool
	// Choices, when set, are the only accepted values of a text input.
	Choices []string
}

// ActionSpec describes one action.
type ActionSpec struct {
	ID, Title, Description string
	Inputs, Outputs        []ActionParam
}

// Actions lists the actions every host implements, in display order. Outputs
// are typed so later steps (of any app) can use them as variables.
func Actions() []ActionSpec {
	thread := []ActionParam{
		{Name: "message_link", Title: "Message link", Description: "Link to the message or thread (use the trigger's message link). Leave empty when channel and message are set.", Type: ParamLink},
		{Name: "channel_id", Title: "Channel", Description: "Channel of the message. Not needed with a message link.", Type: ParamChannel},
		{Name: "message_ts", Title: "Message", Description: "The message; a reply selects its whole thread. Not needed with a message link.", Type: ParamMessage},
	}
	actor := ActionParam{Name: "user_id", Title: "Person running the workflow", Description: "Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it shares a private conversation or acts as an archive owner.", Type: ParamUser}
	searchActor := actor
	searchActor.Required = true
	searchActor.Description = "Use the person who reacted or started the workflow. ChatKeeper asks this person to confirm before it returns results."
	deleteActor := actor
	deleteActor.Required = true
	deleteActor.Description = "Use the person who reacted or started the workflow. Must be a ChatKeeper cleanup owner: ChatKeeper sends them a confirmation and deletes only after they confirm."
	inputs := func(extra ...ActionParam) []ActionParam {
		return append(append(append([]ActionParam{}, thread...), actor), extra...)
	}
	archiveLink := ActionParam{Name: "archive_link", Title: "Archive link", Description: "Link to the archived thread in ChatKeeper (opens on the computer or server running ChatKeeper)", Type: ParamLink, Required: true}
	return []ActionSpec{
		{ID: ActionExportThread, Title: "Export thread", Description: "Archive the thread and return it as JSON, Markdown and text for the next steps (for example, create a file in cloud storage).",
			Inputs: inputs(ActionParam{Name: "format", Title: "Format", Description: "Which outputs to fill: all (default), json, markdown or text. Others stay empty, which keeps the step small.", Type: ParamText, Choices: []string{FormatAll, FormatJSON, FormatMarkdown, FormatText}}),
			Outputs: []ActionParam{
				{Name: "thread_json", Title: "Thread JSON", Description: "The thread as JSON (schema chatkeeper.thread.v1): messages, authors, reactions, file details and links", Type: ParamText},
				{Name: "thread_markdown", Title: "Thread Markdown", Description: "The thread as a Markdown document", Type: ParamText},
				{Name: "thread_text", Title: "Thread text", Description: "The thread as plain text", Type: ParamText},
				{Name: "title", Title: "Title", Description: "First line of the thread", Type: ParamText, Required: true},
				{Name: "file_name", Title: "Suggested file name", Description: "Date and title, safe for file names, without extension", Type: ParamText, Required: true},
				{Name: "message_count", Title: "Message count", Description: "Messages in the archived thread", Type: ParamCount, Required: true},
				{Name: "participants", Title: "Participants", Description: "People who wrote in the thread", Type: ParamUsers},
				{Name: "permalink", Title: "Thread link", Description: "Link to the original thread", Type: ParamLink},
				{Name: "channel_id", Title: "Channel", Description: "Channel of the thread", Type: ParamChannel, Required: true},
				{Name: "root_ts", Title: "Thread message", Description: "First message of the thread", Type: ParamMessage, Required: true},
				archiveLink,
				{Name: "export_link", Title: "Full JSON link", Description: "Link to the complete JSON in ChatKeeper, for threads too long for a workflow", Type: ParamLink, Required: true},
				{Name: "truncated", Title: "Truncated", Description: "True when the thread was too long and later messages were left out of the text outputs; the full thread is at the Full JSON link", Type: ParamFlag, Required: true},
			}},
		{ID: ActionArchiveThread, Title: "Archive thread", Description: "Save the thread to the ChatKeeper archive now.",
			Inputs: inputs(),
			Outputs: []ActionParam{
				archiveLink,
				{Name: "archive_id", Title: "Archive id", Description: "workspace/channel/thread id of the archived thread", Type: ParamText, Required: true},
				{Name: "thread_link", Title: "Thread link", Description: "Link to the original thread", Type: ParamLink},
				{Name: "thread_title", Title: "Thread title", Description: "First line of the thread", Type: ParamText},
				{Name: "message_count", Title: "Message count", Description: "Messages in the archived thread", Type: ParamCount, Required: true},
				{Name: "json_path", Title: "JSON file", Description: "Path of the thread's JSON export on the computer or server running ChatKeeper", Type: ParamText, Required: true},
			}},
		{ID: ActionSaveFile, Title: "Save thread file", Description: "Archive the thread and save it as a file in ChatKeeper's export folder. Point that folder at a synced cloud folder (for example a desktop sync folder) to store threads there.",
			Inputs: inputs(ActionParam{Name: "format", Title: "Format", Description: "json (default), markdown or text", Type: ParamText, Choices: []string{FormatJSON, FormatMarkdown, FormatText}},
				ActionParam{Name: "folder", Title: "Subfolder", Description: "Optional subfolder inside the export folder, for example a project name", Type: ParamText}),
			Outputs: []ActionParam{
				{Name: "file_path", Title: "File path", Description: "Where the file was saved, on the computer or server running ChatKeeper", Type: ParamText, Required: true},
				{Name: "file_name", Title: "File name", Description: "Name of the saved file", Type: ParamText, Required: true},
				{Name: "bytes", Title: "File size", Description: "Size of the file in bytes", Type: ParamCount, Required: true},
				{Name: "title", Title: "Title", Description: "First line of the thread", Type: ParamText, Required: true},
				{Name: "message_count", Title: "Message count", Description: "Messages in the archived thread", Type: ParamCount, Required: true},
				archiveLink,
			}},
		{ID: ActionDeleteThread, Title: "Delete thread from source", Description: "Delete an archived, verified thread from the chat. Every ChatKeeper cleanup safety check applies.",
			Inputs: append(append([]ActionParam{}, thread...), deleteActor),
			Outputs: []ActionParam{
				{Name: "status", Title: "Status", Description: "deleted, or cleaned when it was already deleted", Type: ParamText, Required: true},
				{Name: "deleted_count", Title: "Deleted messages", Description: "Messages deleted by this step", Type: ParamCount, Required: true},
				archiveLink,
			}},
		{ID: ActionSearchArchive, Title: "Search archive", Description: "Search the ChatKeeper archive and return the top results as text and JSON.",
			Inputs: []ActionParam{
				{Name: "query", Title: "Search for", Description: "Words to search for", Type: ParamText, Required: true},
				{Name: "limit", Title: "Maximum results", Description: "1 to 20; default 5", Type: ParamCount},
				searchActor,
			},
			Outputs: []ActionParam{
				{Name: "results_text", Title: "Results", Description: "Top results, one per line, with links", Type: ParamText, Required: true},
				{Name: "results_json", Title: "Results JSON", Description: "Top results as a JSON array of {title, snippet, channel, root_ts, archive_link}", Type: ParamText, Required: true},
				{Name: "result_count", Title: "Result count", Description: "Number of results returned", Type: ParamCount, Required: true},
			}},
	}
}

// ActionRequest is one invocation, already translated by the plugin. Thread
// names the thread root (the plugin resolves replies to their root).
// OutputLimit is the platform's per-output size limit in bytes (0: none);
// the host fits long text outputs under it.
//
// Actor is the person the automation names for this run. Whoever built the
// automation chooses it, so it only says whom to ask: hosts never authorize
// with it. VerifiedActor is set only when the platform itself attested who
// acted (for example the person who clicked a confirmation sent to Actor).
// Access, when set, answers who may read a channel; without it hosts treat
// every channel as unreadable. Hosts return content only to a VerifiedActor
// who is a member of the channel, public or private: automation platforms
// may let guests run automations, so a public channel is not proof that the
// person running one may read it.
type ActionRequest struct {
	Action        string
	Thread        Key
	Actor         string
	VerifiedActor string
	Access        ActionAccess
	Query         string
	Format        string
	Folder        string
	Limit         int
	OutputLimit   int
}

// ActionAccess reports channel membership from the platform. Errors mean
// "unknown" and callers must deny.
type ActionAccess interface {
	// Member reports whether user is a member of channel. The answer may be
	// remembered for a short time.
	Member(ctx context.Context, user, channel string) (bool, error)
	// MemberNow is Member asked of the platform now, never a remembered
	// answer.
	MemberNow(ctx context.Context, user, channel string) (bool, error)
}

// ConfirmError is returned to the plugin (through ActionComplete) when an
// action needs a platform-attested person: the plugin asks Actor to confirm
// in the platform and dispatches the request again with VerifiedActor set to
// whoever confirmed, or reports the step failed. Prompt says what the person
// is approving and must be safe to display.
type ConfirmError struct{ Prompt string }

func (e *ConfirmError) Error() string { return "confirmation required: " + e.Prompt }

// NeedsConfirmation reports whether err asks for a confirmation.
func NeedsConfirmation(err error) (*ConfirmError, bool) {
	var c *ConfirmError
	ok := errors.As(err, &c)
	return c, ok
}

// ActionResult carries outputs keyed by ActionParam.Name; counts are int,
// flags bool and user lists []string.
type ActionResult struct {
	Outputs map[string]any
}

// ActionComplete reports an action's outcome back to the platform. The host
// calls it exactly once; err's message is shown to the person who ran it and
// must be safe to display.
type ActionComplete func(context.Context, ActionResult, error)

// ActionDispatcher is supplied by the host through Env.Actions when actions
// are enabled for a workspace. Dispatch must return promptly: the host runs
// the action on its own bounded pool, which may outlive the session (a delete
// suspends capture, which stops the session), and then calls complete. When
// the pool is full Dispatch rejects the request by calling complete with a
// "busy" error on the caller's goroutine before returning.
type ActionDispatcher interface {
	Dispatch(ActionRequest, ActionComplete)
}

// ActionListener is an optional Session extension. The host stops a
// workspace's session while it deletes from the source, and the platform
// fails an action it cannot deliver in words of its own. ListenActions keeps
// actions, and the confirmations they ask for, arriving meanwhile: it blocks
// like Start until ctx ends. Every other event the platform routes to this
// connection is handed to sink exactly as Start would hand it, so that none
// is lost while this connection is the live one; the host keeps them for
// capture's next run. A {Kind: "backfill"} event is sent on every connection
// after the first, when events may have been missed. ready is called
// whenever a connection is open and the platform delivers to it, so the host
// can stop capture's connection only after this one took over. The host
// calls it on a session of its own, never on one it also runs Start on.
type ActionListener interface {
	ListenActions(ctx context.Context, sink EventSink, ready func()) error
}

// ActionSetup is an optional Plugin extension describing how a person adds the
// actions to the platform's automation tool.
type ActionSetup interface {
	ActionSetup([]ActionSpec) ActionGuide
}

// ActionGuide is shown in Settings. Manifest, when set, is the full platform
// app configuration that also declares the actions. Steps repeats the actions
// with the titles the platform shows.
type ActionGuide struct {
	Title, Instructions, Requirements, Manifest string
	Links                                       []Link
	Steps                                       []ActionSpec
	// Help lists HelpTopic keys (SetupGuide) with step-by-step guidance for
	// each click in the platform's own UI, shown as "?" popovers.
	Help []string
}

// Workflow modes. In WorkflowBuiltin the host runs a fixed sequence of steps
// whenever the archive trigger matches (works on every platform plan); in
// WorkflowBuilder the platform's own automation tool calls the actions.
const (
	WorkflowBuiltin = "builtin"
	WorkflowBuilder = "builder"
)

// BuiltinWorkflow is the fixed-order workflow: archive, save a thread file,
// notify, delete from the source. Archive is on by default and every other
// step off. The other steps act on the saved copy, so none of them may be on
// while archive is off (the configuration is refused).
type BuiltinWorkflow struct {
	Mode string
	// SaveOff turns the archive step off: a reaction saves nothing, so the
	// workflow does nothing. An explicit request (an action, "save now")
	// still archives.
	SaveOff bool
	// StepsOff records that the user turned the platform's automation
	// steps off, so saving a live-connection token never turns them on.
	StepsOff bool
	SaveFile SaveFileStep
	Notify   NotifyStep
	Delete   DeleteStep
}

// SaveFileStep writes the thread into the export folder. Folder is a
// subfolder template ({channel}, {workspace}, {yyyy}, {mm}, {dd}).
type SaveFileStep struct {
	Enabled        bool
	Format, Folder string
}

// NotifyStep reacts to and/or replies in the archived thread.
type NotifyStep struct {
	Enabled  bool
	Reaction string
	Reply    bool
}

// DeleteStep deletes the archived thread from the source after Undo, through
// every cleanup gate. Marker, when set, is a reaction the host adds to the
// thread's root while the delete waits for its undo window and removes when
// the delete is called off. InThread lets a cleanup owner's approval reaction
// on any message of the thread count, not only on the root.
type DeleteStep struct {
	Enabled  bool
	Undo     time.Duration
	Marker   string
	InThread bool
}

// Builtin reports whether the host runs the built-in workflow.
func (w Workspace) Builtin() bool { return w.Workflow.Mode != WorkflowBuilder }

// ApprovalInThread reports whether a cleanup owner's approval on any message
// of a thread authorizes deleting the whole thread (the built-in Delete step
// with InThread); otherwise only an approval on the root does.
func (w Workspace) ApprovalInThread() bool {
	return w.Builtin() && w.Workflow.Delete.Enabled && w.Workflow.Delete.InThread
}

// Notice is what the built-in workflow's notify step posts. Remove takes
// Reaction off the root instead of adding it (Text must be empty).
type Notice struct {
	Reaction, Text string
	Remove         bool
}

// Notifier is an optional Plugin extension: it adds Reaction to the thread's
// root and/or posts Text as a reply in the thread. An already present
// reaction is success; so is removing a reaction or message that is gone.
type Notifier interface {
	Notify(ctx context.Context, ws Workspace, env Env, k Key, n Notice) error
}

// ChannelOrder is an optional Plugin extension for a platform that orders
// the messages of a channel itself. The host only ever compares its two
// answers with each other, never with a clock of its own, and only within
// one channel: a thread posted after the newest message of a reading taken
// once a rule was in force did not exist when that rule began, so it
// carries no reaction older than the rule.
type ChannelOrder interface {
	// Newest is when the newest message of channel was posted, as the
	// platform dates its own messages, read with a request sent after the
	// call began; the zero time for an empty channel. No first message
	// that existed when the platform answered is dated later. An answer
	// that cannot be read is an error.
	Newest(ctx context.Context, ws Workspace, env Env, channel string) (time.Time, error)
	// Posted is when the first message of thread k was posted, on the
	// same scale; false when k does not say.
	Posted(k Key) (time.Time, bool)
}
