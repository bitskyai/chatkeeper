package web

// The workflow editor posts these field names to applyRule, from the
// Workflow page and from setup screen 2 alike. They are today's names.
const (
	fieldWho           = "who"            // whoOwner, whoPeople or whoAny
	fieldWhoChanged    = "who_changed"    // set when the choice of who was just changed
	fieldOwners        = "owners"         // one value per chosen person
	fieldOwnersConsent = "owners_consent" // set once the person agreed to who may delete
	fieldReaction      = "reaction"       // the trigger emoji's short name
	fieldChannelMode   = "channel_mode"   // channelsAuto or channelsPick
	fieldChannels      = "channels"       // one value per ticked channel
	fieldDelete        = "delete"         // "on" or "off"
	fieldConsent       = "consent"        // set once the person agreed to deleting
	fieldMinutes       = "minutes"        // how long a delete waits
	fieldOptions       = "options"        // "1" when More options was posted
	fieldSave          = "save"           // the Save step: "on" among its values, else off
	fieldSaveFile      = "save_file"
	fieldSaveFolder    = "save_folder"
	fieldNotify        = "notify"
	fieldMarker        = "marker"
	fieldMark          = "mark"        // the Mark switch: "on" among its values, else off
	fieldRecommended   = "recommended" // "Use recommended settings"
)

// workflowFields lists every field of the editor's form.
var workflowFields = []string{fieldWho, fieldWhoChanged, fieldOwners, fieldOwnersConsent, fieldReaction, fieldChannelMode, fieldChannels, fieldDelete, fieldConsent, fieldMinutes, fieldOptions, fieldSave, fieldSaveFile, fieldSaveFolder, fieldNotify, fieldMarker, fieldMark, fieldRecommended}

// Values of fieldWho and fieldChannelMode.
const (
	whoOwner     = "owner"
	whoPeople    = "people"
	whoAny       = "any"
	channelsAuto = "auto"
	channelsPick = "pick"
)

// Modes of the workflow editor.
const (
	editorPage  = "page"
	editorSetup = "setup"
)

// workflowEditorView is what {{template "workflow-editor" .}} takes. Mode
// is editorPage or editorSetup. Consent is set while the person must agree
// to deleting before it is saved. Legacy lists older settings still in
// effect, in words. Sentence is the workflow as words. The embedded
// rulesView holds today's form values.
type workflowEditorView struct {
	Mode     string
	Consent  bool
	Legacy   []string
	Sentence sentenceView
	*rulesView
}
