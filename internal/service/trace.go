package service

import "context"

// Trace collects what a call is about, even if it is refused, for the history
// of the owner. It is neither shown to the connection nor written in the log.
type Trace struct {
	Items  []TraceItem
	Detail string
}

// TraceItem is a file or a folder that a call is about.
type TraceItem struct {
	Path   string
	Target string // Folder it is moved or copied to, or its new path.
	Status string // Outcome of its move, as in MoveStatus.
}

type traceKey struct{}

// WithTrace returns the context of a call to trace.
func WithTrace(ctx context.Context, t *Trace) context.Context {
	return context.WithValue(ctx, traceKey{}, t)
}

// traceOf returns the trace of a call, or one that nobody reads.
func traceOf(ctx context.Context) *Trace {
	if t, ok := ctx.Value(traceKey{}).(*Trace); ok {
		return t
	}
	return &Trace{}
}

// touch adds what an identifier designates to the trace.
func touch(ctx context.Context, p string) {
	t := traceOf(ctx)
	t.Items = append(t.Items, TraceItem{Path: p})
}

// aim tells where the last item of the trace goes.
func aim(ctx context.Context, target string) {
	if t := traceOf(ctx); len(t.Items) > 0 {
		t.Items[len(t.Items)-1].Target = target
	}
}

// settle replaces the folder of an item by the item, once its path is known.
func settle(ctx context.Context, p string) { traceOf(ctx).Items = []TraceItem{{Path: p}} }

// moving turns the traced destination and its sources into moves.
func (t *Trace) moving() {
	if len(t.Items) < 2 {
		return
	}
	to := t.Items[0].Path
	t.Items = t.Items[1:]
	for i := range t.Items {
		t.Items[i].Target = to
	}
}
