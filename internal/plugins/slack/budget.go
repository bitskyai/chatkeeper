package slack

// newGate returns the gate of one workspace token. Until budgets exist it
// lets every call through.
func newGate() callGate { return openGate{} }
