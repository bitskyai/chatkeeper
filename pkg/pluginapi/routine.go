package pluginapi

import "context"

type routineKey struct{}

// WithRoutine marks the work done with the returned context as routine or
// not. Routine work is what the host does on a timer with nobody waiting for
// it: the periodic check of every watched channel, which reads every marked
// thread again and so is what uses up a plugin's allowance of calls. A
// plugin that budgets its calls sends routine work at an even pace and
// keeps a share back from it, for the work somebody waits for: a new
// reaction, a deletion that is due, what a person just asked for, the first
// check after a change to the workflow. Work is not routine unless marked.
func WithRoutine(ctx context.Context, routine bool) context.Context {
	return context.WithValue(ctx, routineKey{}, routine)
}

// Routine reports whether ctx was marked routine by WithRoutine.
func Routine(ctx context.Context) bool {
	routine, _ := ctx.Value(routineKey{}).(bool)
	return routine
}
