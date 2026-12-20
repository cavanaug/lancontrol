package switches

import "context"

// PortProtectionOptions apply to a single plan or apply. A force request
// permits only a profile's explicit port protection override.
type PortProtectionOptions struct {
	Force bool
	Warn  func(ports []string, forced bool)
}

type portProtectionKey struct{}

func WithPortProtection(ctx context.Context, options PortProtectionOptions) context.Context {
	return context.WithValue(ctx, portProtectionKey{}, options)
}

func PortProtectionFromContext(ctx context.Context) PortProtectionOptions {
	options, _ := ctx.Value(portProtectionKey{}).(PortProtectionOptions)
	return options
}
