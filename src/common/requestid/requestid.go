package requestid

import "context"

type contextKey struct{}

// WithContext stores the validated request identifier for downstream calls.
func WithContext(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, contextKey{}, value)
}

// FromContext returns the request identifier stored for this request.
func FromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	value, _ := ctx.Value(contextKey{}).(string)
	return value
}
