package shellio

import (
	"context"
	"errors"
)

type previewOnlyKey struct{}

// WithPreviewOnly prevents a command block from applying console changes,
// independently of how its command arguments are interpreted.
func WithPreviewOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, previewOnlyKey{}, true)
}

// CheckApply rejects an apply at the console write boundary in preview-only mode.
func CheckApply(ctx context.Context) error {
	if previewOnly, _ := ctx.Value(previewOnlyKey{}).(bool); previewOnly {
		return errors.New("cannot apply changes in a preview-only configuration block")
	}
	return nil
}
