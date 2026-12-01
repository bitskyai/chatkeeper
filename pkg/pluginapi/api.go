// Package pluginapi is the versioned, platform-neutral contract for built-in plugins.
// Sessions must honor context cancellation and must not leave goroutines behind.
package pluginapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"sync"
	"time"
)

const APIVersion = 1

var ErrUnsupported = errors.New("unsupported capability")
var ErrInvalid = errors.New("invalid content")

type Credentials map[string]string

func (Credentials) Format(s fmt.State, _ rune)   { _, _ = io.WriteString(s, "[redacted]") }
func (Credentials) LogValue() slog.Value         { return slog.StringValue("[redacted]") }
func (Credentials) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }

type Capabilities struct{ ReadHistory, Realtime, Delete bool }
type Manifest struct {
	ID, Name, Version string
	APIVersion        int
	Capabilities      Capabilities
	ClaimsLegacy      bool

	DefaultReactions []string
	// Defaults are what a new install starts with (setup writes them; the
	// configuration parser never applies them).
	Defaults InstallDefaults
}

// InstallDefaults name the reactions a new install uses: Trigger saves a
// thread and, from an owner, approves deleting it; Notify is added once the
// thread is saved; Marker shows while a delete waits for its undo window.
type InstallDefaults struct{ Trigger, Notify, Marker string }

// TriggerScope is an optional Plugin extension. It reports whether a reaction
// on any message of a thread is seen (realtime: the live connection is
// configured) and, when only the first message counts, a short note telling
// the user to react there.
type TriggerScope interface {
	TriggerScope(realtime bool) (anywhere bool, note string)
}
type Settings json.RawMessage

// Trigger selects roots to archive. Match "all" (the default, kept for legacy
// configurations) requires every listed reaction; "any" requires at least one.
type Trigger struct {
	Reactions []string `json:"reactions" yaml:"reactions"`
	Who       string   `json:"who" yaml:"who"`
	Owners    []string `json:"owners" yaml:"owners"`
	Match     string   `json:"match,omitempty" yaml:"match,omitempty"`
}

// CleanupApproval requires explicit deletion approval; archive reactions never authorize deletion.
func (w Workspace) CleanupApproval() Trigger {
	if w.Cleanup.Approval != nil {
		return *w.Cleanup.Approval
	}
	return Trigger{}
}

// CleanupStep is one numbered instruction for obtaining the deletion
// credential. Text may mark labels with ** (see HelpText). Copy lists values
// shown with a Copy button; Help is a HelpTopic key shown as a "?"; Link
// appends the OAuthURL link to the step.
type CleanupStep struct {
	Text string
	Copy []string
	Help string
	Link bool
}

type CleanupSetup struct {
	Title, WizardTitle, Details, OAuthURL string
	// Steps are shown inline while deleting other people's posts is on;
	// OwnNote is shown instead while it is off.
	Steps              []CleanupStep
	OwnNote            string
	Members, Reactions []Choice
	// Channels lists channels for the trigger's channel picker; Label is the
	// display name and Group is "member" when the app is already in it.
	Channels []Choice
	// Help lists HelpTopic keys (see SetupGuide); OAuthHelp is the key shown
	// next to the OAuthURL link.
	Help      []string
	OAuthHelp string
}
type CleanupConfigurator interface {
	CleanupSetup(context.Context, Workspace, Env) (CleanupSetup, error)
	// TestCleanupCredential verifies token. pasted is false when no new token
	// was entered and the saved one is being tested, so errors can say so.
	TestCleanupCredential(ctx context.Context, w Workspace, env Env, token string, others, pasted bool) error
}

// CleanupCredentialDescriber is implemented by plugins that can name the kind
// of a stored deletion credential (for example "bot token"). It must
// never return the token itself.
type CleanupCredentialDescriber interface {
	DescribeCleanupCredential(ctx context.Context, w Workspace, env Env, token string) string
}

type CleanupPolicy struct {
	Approval      *Trigger
	Scope         string
	Every         time.Duration
	ScheduleSince time.Time
	Enabled       bool
	AllowOthers   bool
	OwnOnly       bool
	// DeleteOwnPosts lets a member install also delete ChatKeeper's own posts;
	// only the setup wizard writes it, older configs keep their old rules.
	DeleteOwnPosts bool
	MinAge         time.Duration
	TokenEnv       string
}
type Workspace struct {
	Cleanup               CleanupPolicy
	ID, Platform, Storage string
	Channels              []string
	AutoChannels          bool
	Trigger               Trigger
	PollInterval          time.Duration
	Settings              Settings
	// WorkflowSteps exposes Actions() to the platform's automation tool.
	WorkflowSteps bool
	// ExportDir is where workflow steps save thread files (default: app home/exports).
	ExportDir string
	// Workflow configures the built-in workflow the host runs on the trigger.
	Workflow BuiltinWorkflow
}
type Env struct {
	Credentials Credentials
	Log         *slog.Logger
	HTTP        *http.Client
	StateDir    string
	Now         func() time.Time
	// Actions is set when the workspace enables workflow steps.
	Actions ActionDispatcher
	// Vault, when set, keeps short-lived secrets in the app's credential
	// store (keychain or the private secrets file), scoped to the workspace.
	Vault Vault
	// Facts, when set, is where the plugin keeps what it learned about the
	// workspace (see FactReader). Only the plugin reads or writes it.
	Facts FactStore
}

// Vault stores secrets a plugin must keep across a restart, never in its
// state folder. Names match [A-Za-z0-9_]+; Get returns "" for a missing name.
type Vault interface {
	Get(name string) (string, error)
	Set(name, value string) error
	Delete(name string) error
	// List returns the stored names that start with prefix.
	List(prefix string) ([]string, error)
}
type Identity struct{ TeamID, UserID string }
type Channel struct{ ID, Name string }

// ChannelStatus reports whether the connected account can read a channel.
type ChannelStatus struct {
	ID, Name string
	Member   bool
	// Private: the app cannot join the channel by itself; it must be invited.
	Private bool
	Problem string
}

// HealthProber is an optional Plugin extension used by the dashboard: a quick
// check that the platform still accepts the saved connection credential and
// that the app can still read the workspace's channels. It must be cheap
// (a few calls) and never change anything.
type HealthProber interface {
	ProbeHealth(context.Context, Workspace, Env) Health
}

// Health is a dashboard probe result. Parts that could not be checked stay
// zero: a probe that cannot reach the platform reports nothing wrong.
type Health struct {
	// Rejected: the platform refused the saved connection credential.
	Rejected bool
	// Missing lists chosen channels the app is no longer in.
	Missing []ChannelStatus
	// NoChannels: with automatic channels, the app is in no channel at all.
	NoChannels bool
}

// ChannelInspector is an optional Session extension used by diagnostics.
type ChannelInspector interface {
	InspectChannels(context.Context, []string) ([]ChannelStatus, error)
}

// RealtimeReporter is an optional Session extension describing the live
// event connection. Detail is a short user-facing explanation.
type RealtimeReporter interface {
	RealtimeStatus() (connected bool, detail string)
}

// RealtimeFailer is an optional Session extension: why the live connection
// cannot open. It is the zero LiveFailure while the connection is open or is
// only connecting again.
type RealtimeFailer interface {
	RealtimeFailure() LiveFailure
}

// LiveFailure says, for a non-technical reader, why the live connection
// cannot open and how to fix it.
type LiveFailure struct {
	// Text is the plain sentence shown; "" means no failure.
	Text string
	// Code is the platform's own error code, shown only in small print.
	Code string
	// Links open the platform's settings page where the fix is made.
	Links []Link
	// Paste reports whether pasting a new token fixes it, so the dashboard
	// offers the paste box only then.
	Paste bool
}

// ReplyReaction is a reaction on a non-root message, reported by diagnostics only.
type ReplyReaction struct {
	Channel, RootTS, TS, Name string
}

// ReplyInspector is an optional Session extension: it lists reactions placed
// on replies of the given roots so diagnostics can explain why they never match.
type ReplyInspector interface {
	ReplyReactions(context.Context, []RootRef, []string) ([]ReplyReaction, error)
}
type Key struct{ Channel, RootTS string }
type RootRef struct {
	Channel, RootTS string
	Reactions       []Reaction
	Replies         int
}
type Message map[string]any
type Reaction struct {
	Name  string
	Users []string
	Count int
}
type Root struct {
	TS, ThreadTS string
	Reactions    []Reaction
	Raw          Message
}

// Event is a capture hint. ItemTS, when set and different from RootTS, names the
// message inside the thread that a reaction event was about (a reply); the
// runtime re-reads it through ItemReader before it may authorize an archive.
//
// An event of Kind EventChannel says a channel's metadata (its name) changed;
// only Channel is set and the runtime refreshes its cached name.
//
// Reaction, when set, names a reaction of the workspace's rule (its trigger
// or delete approval) that a live event says was just added to the thread.
// It never authorizes anything: the host uses it only to ask a person about
// a thread it would otherwise keep without a word (it was marked while its
// channel was still being checked), and the runtime drops it before the
// hint is queued.
type Event struct{ Channel, RootTS, Kind, ItemTS, Reaction string }

// EventChannel is the Event kind for a renamed (or otherwise changed) channel.
const EventChannel = "channel"

// ItemReader is an optional Session extension for realtime reply reactions: it
// re-reads the reactions on one message of a thread and must verify that the
// message belongs to rootTS. It returns a zero Root when the message is gone.
type ItemReader interface {
	Item(ctx context.Context, channel, rootTS, ts string) (Root, error)
}
type EventSink func(Event) bool

// Blob carries inline bytes or a confined, verified local file reference.
// Both forms are plain serializable data; a future RPC adapter can stream refs.
type Blob struct {
	Size   int64
	SHA256 string
	Data   []byte
	Source *FileSource
}
type FileSource struct{ Root, Path string }
type Object struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type Attachment struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	URL    string `json:"url"`
}
type ArchiveManifest struct {
	// CleanupProof links this generation to the journal whose receipts it folded.
	CleanupProof string            `json:"cleanup_proof,omitempty"`
	Schema       int               `json:"schema"`
	Platform     string            `json:"platform,omitempty"`
	TeamID       string            `json:"team_id"`
	Channel      string            `json:"channel"`
	RootTS       string            `json:"root_ts"`
	Permalink    string            `json:"permalink"`
	MessageCount int               `json:"message_count"`
	Objects      map[string]Object `json:"objects"`
	Files        []Attachment      `json:"files"`
	// Gaps lists items the source referenced but the capture could not store
	// (an unreadable file or author, for example). The rest of the thread is kept.
	Gaps []Gap `json:"gaps,omitempty"`
	// Avatars lists the pictures saved with the thread, one per author.
	Avatars []Avatar `json:"avatars,omitempty"`
}

// Gap is one referenced item that is missing from an archive, with a short,
// credential-free reason suitable for display.
type Gap struct {
	Kind    string `json:"kind"`
	ID      string `json:"id,omitempty"`
	Message string `json:"message,omitempty"`
	Reason  string `json:"reason"`
}

// RawNormalization describes JSON paths to ignore or treat as unordered during raw comparison.
// The "*" path segment visits array elements. MatchKey and MatchValue optionally
// restrict a removal to objects with the specified string field.
type RawNormalization struct {
	Ignore    []RawIgnorePath
	Unordered [][]string
}
type RawIgnorePath struct {
	Path                 []string
	MatchKey, MatchValue string
}

type Snapshot struct {
	// RawNormalization applies only to comparison; raw bytes remain unchanged.
	RawNormalization RawNormalization `json:"-"`
	// RawDocuments contains original transport response bytes; Prepare seals them into Documents.
	RawDocuments map[string][]byte
	// CleanupStatus summarizes the journal state for archive readers.
	CleanupStatus string `json:"cleanup_status,omitempty"`
	// SourceDeletedAt projects verified journal and persisted deletion markers.
	SourceDeletedAt map[string]string `json:"source_deleted_at,omitempty"`
	Manifest        ArchiveManifest
	Messages        []Message
	Users           map[string]Message
	// RawUsers retains optional malformed non-author metadata without rendering it.
	RawUsers  map[string]any
	Blobs     map[string]Blob
	Documents map[string][]byte
}
type ContentHooks interface {
	Validate(context.Context, Snapshot) error
	Text(context.Context, Message, map[string]Message) (string, error)
	Author(context.Context, Message) (string, error)
}
type Plugin interface {
	Manifest() Manifest
	ConfigSchema() json.RawMessage
	CredentialSchema() json.RawMessage
	ParseWorkspace(context.Context, json.RawMessage, Credentials) (Settings, error)
	ValidateWorkspaces(context.Context, []Settings) error
	SetupFlow() []SetupStep
	NewSession(context.Context, Workspace, Env) (Session, error)
	NewCleanupDriver(context.Context, Workspace, Env) (CleanupDriver, error)
	Content() ContentHooks
}
type Session interface {
	Capabilities() Capabilities
	VerifyIdentity(context.Context) (Identity, error)
	Channels(context.Context) ([]Channel, error)
	History(context.Context, string, string) ([]RootRef, error)
	Root(context.Context, string, string) (Root, error)
	Snapshot(context.Context, string, Root, *Snapshot) (Snapshot, error)
	Start(context.Context, EventSink) error
	Stop(context.Context) error
	Reconfigure(context.Context, Workspace) (bool, error)
}
type CleanupDriver interface {
	Verify(context.Context, ArchiveManifest) error
	Reason(context.Context, Message) (string, error)
	Check(context.Context, ArchiveManifest, []Message, []string) error
	Delete(context.Context, ArchiveManifest, Message) error
	Pace(context.Context) error
}

// Link opens a page in the platform's own UI. Help optionally names a
// HelpTopic key (see SetupGuide) shown as a "?" next to the link.
type Link struct{ Label, URL, Help string }

// CopyText is a value the user copies into the platform's own settings, such
// as a permission name or a configuration document. Values containing a newline
// render as a collapsible block.
type CopyText struct{ Label, Value string }

// Choice is a selectable option. Glyph, Image and Group are optional display hints
// (for example an emoji character, a custom image URL and a picker category).
type Choice struct {
	ID, Label string
	// Title is an optional tooltip (for example the id behind a fallback label).
	Title               string
	Glyph, Image, Group string
	Keywords            string
}

// Check is one line of a connection test result.
type Check struct {
	Label, Detail string
	OK            bool
	Optional      bool
}

// ReactionView describes a stored reaction for display.
type ReactionView struct {
	Name, Glyph, Image string
	// MatchNames are trigger names that match this reaction, supplied by the platform.
	MatchNames []string
	Count      int
}

// ReactionRenderer is an optional ContentHooks extension for viewers.
type ReactionRenderer interface {
	Reactions(context.Context, Message) ([]ReactionView, error)
}

// DocumentText is an optional ContentHooks extension for documents people
// read (a thread file). Text returns a message as its platform writes it,
// markup and escapes included; DocumentText returns the same message written
// as Markdown and as plain words, so a document shows what the platform's own
// app shows. Without it documents use Text.
type DocumentText interface {
	DocumentText(context.Context, Message, map[string]Message) (markdown, plain string, err error)
}

// RootReactions is an optional ContentHooks extension: it returns an archived
// message's reactions normalized exactly as the live session reports them, so
// the host can re-apply the trigger rule to a stored root.
type RootReactions interface {
	RootReactions(Message) []Reaction
}
type SetupState map[string]json.RawMessage
type StepResult struct {
	OK          bool
	FieldErrors map[string]string
	Messages    []string
	Data        json.RawMessage
	Choices     []Choice
	// Links and Checks are optional: Prepare may compute links from earlier
	// steps, and Test/Run may report itemized connection results.
	Links  []Link
	Checks []Check
}

// CredentialSlot identifies a secret by prefix without exposing it in a field.
type CredentialSlot struct {
	Key, Label, Prefix string
	Required           bool
	// Why is one sentence saying what the secret is for; LinkURL opens the
	// page where it is copied. Optional marks a slot setup can finish without.
	Why, LinkURL string
	Optional     bool
}

// DeleteAccess describes the verified credential owner's deletion permissions.
// Level is none, own, or all. Note and Fix are safe to show to the user.
type DeleteAccess struct {
	Level     string
	Name      string
	Who       Identity
	Note, Fix string
}

// DeleteAccessor optionally describes deletion access without enabling deletion.
type DeleteAccessor interface {
	DeleteAccess(context.Context, Workspace, Env, string) DeleteAccess
}

// SetupStep is one wizard page. Run validates a submission. Optional hooks:
// Prepare runs when the page is shown (dynamic links, choices); Test runs the
// "Test connection" action without advancing. Skip, when set, labels an explicit
// fallback action that clears this step's secret fields and then calls Run.
// Copy lists values shown with a copy button. Upgrade, when set, labels a
// dashboard action that reopens this step for an existing workspace whose
// secret fields from this step are unset; Prepare, Test and Run then receive the
// workspace's settings as SetupState and its saved credentials.
type SetupStep struct {
	ID, Title, Kind, Body string
	CredentialSlots       []CredentialSlot
	Deferred              bool // Available through upgrades and CLI, outside the required wizard path.
	Links                 []Link
	Copy                  []CopyText
	Upgrade               string
	// UpgradeNeed, when set, is one plain line the dashboard and Rules
	// show while this step's secret fields are unset: what is off without
	// them. UpgradeFix labels its link to the paste box.
	UpgradeNeed, UpgradeFix string
	Schema                  json.RawMessage
	Run                     func(context.Context, SetupState, json.RawMessage, Env) (StepResult, error)
	Prepare                 func(context.Context, SetupState, Env) (StepResult, error)
	Test                    func(context.Context, SetupState, json.RawMessage, Env) (StepResult, error)
	Skip, SkipNote          string
	// Trouble is fallback guidance (plain text, one paragraph per line) that
	// the simple setup shows collapsed under "Having trouble?", so the step's
	// Body can stay one or two short sentences.
	Trouble string
	// Help lists HelpTopic keys shown with this step (see SetupGuide). A
	// schema property can also carry "x-help": "<key>" for a "?" by its field.
	Help []string
}

// HelpTopic is step-by-step guidance for one action the user performs in the
// platform's own UI, shown in a "?" popover. Text wrapped in ** renders bold
// (use it for exact button and field labels); nothing else is interpreted, so
// content is always escaped plain text. Image names a file in HelpAssets
// and Alt describes it; More adds further images shown in order.
// Illustration marks drawn mocks instead of real screenshots.
type HelpTopic struct {
	Key, Title   string
	Steps        []string
	Mistakes     []string
	Image, Alt   string
	More         []HelpImage
	Illustration bool
}

// HelpImage is an extra image of a HelpTopic.
type HelpImage struct{ Image, Alt string }

// Images lists every image of the topic, Image first.
func (t HelpTopic) Images() []HelpImage {
	if t.Image == "" {
		return t.More
	}
	return append([]HelpImage{{Image: t.Image, Alt: t.Alt}}, t.More...)
}

// Permission is one grant the platform asks for. Where says where the user
// adds it in the platform's settings; Why is a one-line plain-language reason.
type Permission struct {
	Name, Where, Why string
}

// PermissionGroup is the set of grants one feature needs. Help lists
// HelpTopic keys explaining how to add them.
type PermissionGroup struct {
	Feature, Summary string
	Required         bool
	Permissions      []Permission
	Help             []string
}

// SetupGuide is an optional Plugin extension: a "what this connection needs"
// summary and "?" help for every action performed in the platform's own UI.
// HelpAssets holds the images HelpTopic.Image refers to; the host serves them
// itself, so they must be bundled with the plugin.
type SetupGuide interface {
	Permissions() []PermissionGroup
	HelpTopics() []HelpTopic
	HelpAssets() fs.FS
}

// AgentSetup is an optional Plugin extension that lets a coding agent run
// setup. SetupManifest returns the platform's app manifest (the single source
// for the wizard's create link and "chatkeeper setup <id> --print-manifest").
// AgentPrompt is a copyable prompt the wizard shows; it must not contain
// credentials. Steps the platform cannot automate stay human clicks.
type AgentSetup interface {
	SetupManifest() string
	AgentPrompt() string
}

var registry = struct {
	sync.RWMutex
	plugins map[string]Plugin
}{plugins: map[string]Plugin{}}

func Register(p Plugin) {
	m := p.Manifest()
	if err := ValidateManifest(m); err != nil {
		panic(err)
	}
	registry.Lock()
	defer registry.Unlock()
	if _, ok := registry.plugins[m.ID]; ok {
		panic("duplicate plugin id")
	}
	if m.ClaimsLegacy {
		for _, prior := range registry.plugins {
			if prior.Manifest().ClaimsLegacy {
				panic("duplicate legacy claim")
			}
		}
	}
	registry.plugins[m.ID] = p
}
func Plugins() []Plugin {
	registry.RLock()
	defer registry.RUnlock()
	ids := make([]string, 0, len(registry.plugins))
	for id := range registry.plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Plugin, 0, len(ids))
	for _, id := range ids {
		out = append(out, registry.plugins[id])
	}
	return out
}
func Lookup(id string) (Plugin, bool) {
	registry.RLock()
	defer registry.RUnlock()
	p, ok := registry.plugins[id]
	return p, ok
}
func Legacy() (Plugin, bool) {
	for _, p := range Plugins() {
		if p.Manifest().ClaimsLegacy {
			return p, true
		}
	}
	return nil, false
}
func ValidateManifest(m Manifest) error {
	if !regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`).MatchString(m.ID) || m.Name == "" || m.Version == "" || m.APIVersion < 1 {
		return errors.New("invalid plugin manifest")
	}
	return nil
}

// ValidateSchema accepts only the form-rendering subset; parsing remains authoritative.
func ValidateSchema(raw json.RawMessage) error {
	var node map[string]any
	if json.Unmarshal(raw, &node) != nil || node == nil {
		return errors.New("invalid schema")
	}
	return schema(node, false)
}
func schema(n map[string]any, item bool) error {
	allowed := map[string]bool{}
	for _, k := range []string{"type", "properties", "items", "enum", "title", "description", "default", "examples", "pattern", "minimum", "maximum", "required", "x-secret", "x-env-default", "x-widget", "x-options-from", "x-help"} {
		allowed[k] = true
	}
	for k := range n {
		if !allowed[k] {
			return errors.New("unsupported schema keyword")
		}
	}
	typ, _ := n["type"].(string)
	switch typ {
	case "object", "string", "integer", "number", "boolean", "array":
	case "":
		if _, ok := n["enum"]; !ok {
			return errors.New("missing schema type")
		}
	default:
		return errors.New("unsupported schema type")
	}
	if item && typ != "string" && typ != "" {
		return errors.New("array must contain strings")
	}
	if props, ok := n["properties"]; ok {
		p, valid := props.(map[string]any)
		if !valid || typ != "object" {
			return errors.New("invalid schema properties")
		}
		for _, v := range p {
			m, ok := v.(map[string]any)
			if !ok {
				return errors.New("invalid property")
			}
			if err := schema(m, false); err != nil {
				return err
			}
		}
	}
	if examples, present := n["examples"]; present {
		values, ok := examples.([]any)
		if !ok || typ != "string" {
			return errors.New("examples must be strings")
		}
		for _, v := range values {
			if _, ok := v.(string); !ok {
				return errors.New("examples must be strings")
			}
		}
	}
	if typ == "array" {
		m, ok := n["items"].(map[string]any)
		if !ok {
			return errors.New("array requires items")
		}
		return schema(m, true)
	}
	return nil
}

// CleanupOffline checks platform policy without credentials or network access.
type CleanupOffline interface {
	CleanupReason(Workspace, Message) string
}

// CleanupStatus classifies safe mutation failures without leaking transport details.
type CleanupError struct{ Status, Reason string }

func (e *CleanupError) Error() string { return e.Reason }

// CleanupBoundary validates source-specific workspace identity offline.
type CleanupBoundary interface {
	CleanupBoundary(Workspace, ArchiveManifest) string
}

// SimpleSetup supplies platform-specific choices for the three-screen setup.
// Rule input uses channels and reactions; returned Data is validated setup state.
// Choices use Group "member" for joined channels, "public" for joinable channels.
type SimpleSetup interface {
	SetupRule(context.Context, SetupState, json.RawMessage, Env) (StepResult, error)
	SetupPeople(context.Context, SetupState, Env) ([]Choice, error)
	PostTestThread(context.Context, Workspace, Env, string) error
}
