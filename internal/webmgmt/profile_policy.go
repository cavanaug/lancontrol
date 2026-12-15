package webmgmt

import "context"

type verifiedOnlyKey struct{}

// WithVerifiedOnly excludes draft profiles during discovery.
func WithVerifiedOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, verifiedOnlyKey{}, true)
}

func VerifiedOnly(ctx context.Context) bool {
	return ctx.Value(verifiedOnlyKey{}) == true
}
