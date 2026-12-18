package adapters

import "context"

type requestUsageContextKey struct{}

// RequestUsage contains only accounting data from one dispatched HTTP request.
// A missing count remains distinct from a provider-reported zero.
type RequestUsage struct {
	Tokens     TokenUsage
	StatusCode int
}

// WithRequestUsage observes each provider attempt, including compatibility
// fallbacks. It never changes dispatch authorization or exposes response text.
func WithRequestUsage(ctx context.Context, observe func(RequestUsage)) context.Context {
	return context.WithValue(ctx, requestUsageContextKey{}, observe)
}

func reportRequestUsage(ctx context.Context, body []byte, statusCode int) {
	if observe, ok := ctx.Value(requestUsageContextKey{}).(func(RequestUsage)); ok && observe != nil {
		observe(RequestUsage{Tokens: extractReportedTokenUsage(body), StatusCode: statusCode})
	}
}

// ReportedTokenUsage applies the same provider accounting rules to the bounded
// local desktop Observer transport, which intentionally uses its own client.
func ReportedTokenUsage(body []byte) TokenUsage {
	return extractReportedTokenUsage(body)
}
