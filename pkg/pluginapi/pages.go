package pluginapi

// The names of ChatKeeper's pages, as the navigation shows them. Sentences a
// person reads outside the browser (a workflow step's error in the platform,
// the setup help) name pages through these, so a renamed page is changed in
// one place.
const (
	PageHome     = "Home"
	PageWorkflow = "Workflow"
	PageSaved    = "Saved threads"
	PageActivity = "Activity"
	PageSettings = "Settings"
)

// StepsOffWords is what a workflow step says while Run workflow steps is off.
const StepsOffWords = "Workflow steps are turned off. In ChatKeeper open " + PageSettings + " and turn on Run workflow steps."
