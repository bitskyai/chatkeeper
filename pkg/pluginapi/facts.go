package pluginapi

import (
	"context"
	"encoding/json"
	"time"
)

// Facts are the locally stored copy of what a platform told us about a
// workspace: who is in it, its channels, its emoji, its plan. (Snapshot
// already means a saved thread, so the stored copy is called facts.) Pages
// read facts and never the platform; the plugin alone refreshes them.

// FactKind names one stored record of a workspace.
type FactKind string

const (
	FactIdentity FactKind = "identity"
	FactPlan     FactKind = "plan"
	FactAdmin    FactKind = "admin"
	FactPeople   FactKind = "people"
	FactChannels FactKind = "channels"
	FactEmoji    FactKind = "emoji"
	FactHealth   FactKind = "health"
)

// FactKinds lists every kind, in the order they are refreshed.
var FactKinds = []FactKind{FactIdentity, FactPlan, FactAdmin, FactPeople, FactChannels, FactEmoji, FactHealth}

// FactRecord is what is stored: one per (workspace, kind).
type FactRecord struct {
	Workspace string
	Kind      FactKind
	// Version is the plugin's encoding of Data; a record with another version is ignored.
	Version int
	// Data is the raw platform answer, private to the plugin; never a token.
	Data      json.RawMessage
	FetchedAt time.Time
	// Problem is the last refresh error in words; Data keeps the last good value.
	Problem string
}

// FactStore is where records are stored. The host owns it and hands it to
// the plugin in Env.Facts. It is safe for concurrent use.
type FactStore interface {
	Get(workspace string, kind FactKind) (FactRecord, bool)
	Put(FactRecord) error
	// Forget drops every record of a workspace: it was removed, or its token replaced.
	Forget(workspace string) error
}

// Person kinds.
const (
	KindPerson = "person"
	KindBot    = "bot"
)

// Person is someone, or something, that can react.
type Person struct {
	ID, Label string
	// Title is an optional tooltip (for example the id behind a fallback label).
	Title string
	// Kind is KindPerson or KindBot.
	Kind string
	// Badge is a short word shown next to a bot's name (for example "APP").
	Badge string
}

// Emoji is one emoji a workspace can react with. A custom emoji has an Image
// and no Glyph.
type Emoji struct {
	Name, Glyph, Image, Group string
	Keywords                  []string
}

// Plan states.
const (
	PlanFree    = "free"
	PlanPaid    = "paid"
	PlanUnknown = "unknown"
)

// Plan is what the workspace pays for. Name is the platform's own word for it.
type Plan struct{ State, Name string }

// Capability states.
const (
	CapabilityOK          = "ok"
	CapabilityLimited     = "limited"
	CapabilityUnavailable = "unavailable"
	CapabilityUnknown     = "unknown"
)

// Capability says whether one thing works in this workspace and, when it
// does not, why and what fixes it. Why is one sentence safe to show.
type Capability struct {
	Key, State, Why  string
	FixLabel, FixURL string
}

// RateState is the platform's slow-down state and the capture pace in use.
type RateState struct {
	// Until: the platform asked us to wait until then; zero: not waiting.
	Until  time.Time
	Method string
	// CaptureEvery is the polling interval in use; zero: the configured one.
	CaptureEvery time.Duration
	// CaptureWhy says why it was stretched, in words from the plugin.
	CaptureWhy string
}

// WorkspaceFacts is what pages read. It is built from the records on every
// call; no field is fetched on demand.
type WorkspaceFacts struct {
	People       []Person
	Channels     []Choice
	Emoji        []Emoji
	Plan         Plan
	Capabilities []Capability
	Rate         RateState
	// FetchedAt is zero for a kind never read yet.
	FetchedAt map[FactKind]time.Time
	Problems  map[FactKind]string
	// Self is every id by which the platform knows this app itself (for
	// Slack: its bot user, its bot and its app), as the token answered, never
	// by name. People never lists them, and a save refuses them: the app's
	// own reactions would start the workflow.
	Self []string
}

// FactReader is an optional Plugin extension and the only way the host reads
// or refreshes facts.
type FactReader interface {
	// Facts never calls the platform. It answers from the store however old
	// the records are, and at most asks the plugin's refresher to refresh
	// what is past its "kept for" time.
	Facts(ctx context.Context, ws Workspace, env Env) WorkspaceFacts
	// Refresh is for when a person asked (Refresh list, Check again, a token
	// paste, the update panel). It runs now, ahead of background work, joins
	// a refresh already running and returns when the record is written.
	Refresh(ctx context.Context, ws Workspace, env Env, kind FactKind) error
}

// CapturePacer is an optional Plugin extension. The runtime asks it before
// each polling round; reason is "" when the interval is base.
type CapturePacer interface {
	NextCapture(ws Workspace, channels int, base time.Duration) (interval time.Duration, reason string)
}

// CapabilityReporter is an optional Plugin extension. Capabilities is
// computed from the stored facts and never calls the platform.
type CapabilityReporter interface {
	Capabilities(ctx context.Context, ws Workspace, env Env) []Capability
}

// What an app update is wanted for.
const (
	WantPlan  = "plan"
	WantSteps = "steps"
)

// AppUpdate is what a person changes in the platform's app settings: the
// Lines to add, or the FullManifest to paste, at EditURL; then InstallURL.
type AppUpdate struct {
	Lines                             []string
	FullManifest, EditURL, InstallURL string
}

// AppUpdater is an optional Plugin extension. want holds WantPlan, WantSteps or both.
type AppUpdater interface {
	AppUpdate(ctx context.Context, ws Workspace, env Env, want []string) AppUpdate
}

// AppUpdateCheck answers "Check again" on the update panel: Done when
// nothing is missing any more, Sentence saying what was found, and Retoken
// naming the credential slots to paste again when the platform issued new ones.
type AppUpdateCheck struct {
	Done     bool     `json:"done"`
	Sentence string   `json:"sentence"`
	Retoken  []string `json:"retoken"`
}

// PasteResult answers a pasted token: the Slot it belongs to, the slot it
// was moved from when it was pasted into another field, whose it is
// (Identity) and, when it cannot be used, the Problem in words.
type PasteResult struct {
	Slot      string `json:"slot"`
	MovedFrom string `json:"moved_from"`
	Identity  string `json:"identity"`
	Problem   string `json:"problem"`
}

// Avatar is a person's picture saved inside a thread when it is saved, so
// the viewer never loads one from the platform. Path is the blob's path in
// the saved thread.
type Avatar struct {
	User   string `json:"user"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}
