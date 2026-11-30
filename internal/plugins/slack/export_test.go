package slack

// AskPlanScope makes the update panel ask for the plan scope, as it does
// once the manifest carries it; the returned function puts it back.
func AskPlanScope(v bool) (restore func()) {
	old := askPlanScope
	askPlanScope = v
	return func() { askPlanScope = old }
}

// PlanScope is the scope that reads the workspace's plan.
const PlanScope = planScope

// DeepPage switches the deep link of one settings page on or off.
func DeepPage(page string, on bool) (restore func()) {
	old := deepPages[page]
	deepPages[page] = on
	return func() { deepPages[page] = old }
}

// SlotLinks is where each token is copied from.
func SlotLinks(teamID, appID string) map[string]string { return slotLinks(teamID, appID) }
