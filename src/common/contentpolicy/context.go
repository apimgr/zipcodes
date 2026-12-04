package contentpolicy

import "context"

type deniedKey struct{}

func WithDenied(ctx context.Context, ids map[string]struct{}) context.Context {
	return context.WithValue(ctx, deniedKey{}, ids)
}

func Denies(ctx context.Context, resourceType, canonicalID string) bool {
	ids, _ := ctx.Value(deniedKey{}).(map[string]struct{})
	_, denied := ids[resourceType+":"+canonicalID]
	return denied
}

func HasDenied(ctx context.Context) bool {
	ids, _ := ctx.Value(deniedKey{}).(map[string]struct{})
	return len(ids) > 0
}
