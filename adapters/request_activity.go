package adapters

import (
	"context"
	"time"
)

type requestActivityContextKey struct{}

// WithRequestActivity installs an optional passive observer of provider HTTP
// requests. It runs only after dispatch authorization succeeds. The returned
// function is called when the HTTP request (including reading its body) ends.
// This hook does not modify the request, deadline, or accounting callback.
func WithRequestActivity(ctx context.Context, hook func(context.Context, time.Duration) func()) context.Context {
	return context.WithValue(ctx, requestActivityContextKey{}, hook)
}

func beginRequestActivity(ctx context.Context, timeout time.Duration) func() {
	if hook, ok := ctx.Value(requestActivityContextKey{}).(func(context.Context, time.Duration) func()); ok && hook != nil {
		if done := hook(ctx, timeout); done != nil {
			return done
		}
	}
	return func() {}
}
