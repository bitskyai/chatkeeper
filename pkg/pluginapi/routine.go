package pluginapi

import "context"

type routineKey struct{}

// WithRoutine marks the work done with the returned context as routine or
// not. Routine work is what the host does on a timer with nobody waiting for
// it: the periodic check of every watched channel, which reads every marked
// thread again and so is what uses up a plugin's allowance of calls. A
// plugin that budgets its calls sends routine work at an even pace; what
// somebody waits for (a new reaction, a deletion that is due, what a person
// just asked for, the first check after a change to the workflow) is not
// paced. Work is not routine unless marked. See WithSweep for the share a
// plugin keeps back.
func WithRoutine(ctx context.Context, routine bool) context.Context {
	return context.WithValue(ctx, routineKey{}, routine)
}

// Routine reports whether ctx was marked routine by WithRoutine.
func Routine(ctx context.Context) bool {
	routine, _ := ctx.Value(routineKey{}).(bool)
	return routine
}

type sweepKey struct{}

// WithSweep marks the work done with the returned context as part of a
// check of every watched channel, or not. Such a check reads every marked
// thread again whether it runs on the timer (routine) or is waited for (the
// first of a session, the one after a change to the workflow), so either
// kind can use a plugin's allowance up. A plugin that budgets its calls
// keeps a share back from every such check for the work about one thread
// that somebody waits for: a new reaction, a deletion that is due. Only the
// routine check is also paced.
func WithSweep(ctx context.Context, sweep bool) context.Context {
	return context.WithValue(ctx, sweepKey{}, sweep)
}

// Sweep reports whether ctx belongs to a check of every channel: marked by
// WithSweep, or routine.
func Sweep(ctx context.Context) bool {
	if sweep, ok := ctx.Value(sweepKey{}).(bool); ok {
		return sweep
	}
	return Routine(ctx)
}
