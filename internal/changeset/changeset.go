// Package changeset defines the typed boundary for device change-set drivers.
package changeset

import "context"

type Operation[T any] struct {
	Step     int
	Mutation T
	Force    bool
}

type Persistence struct {
	SaveMode string `json:"save_mode"`
}

type Step struct {
	Step        int          `json:"step"`
	Status      string       `json:"status"`
	Before      any          `json:"before,omitempty"`
	After       any          `json:"after,omitempty"`
	Persistence *Persistence `json:"persistence,omitempty"`
	Warnings    []string     `json:"warnings,omitempty"`
}

type Preview struct {
	Steps    []Step `json:"steps"`
	Baseline any    `json:"-"`
}

type Result struct {
	Steps     []Step `json:"steps"`
	Attempted bool   `json:"-"`
}

type Service[T any] interface {
	PreviewChangeSet(context.Context, []Operation[T]) (Preview, error)
	CommitChangeSet(context.Context, []Operation[T], *Preview) (Result, error)
}

// GuardedService can revalidate additional read-only conditions while holding
// the same device lock as the write. The guard must only perform reads.
type GuardedService[T any] interface {
	Service[T]
	CommitGuardedChangeSet(context.Context, []Operation[T], *Preview, func(context.Context) error) (Result, error)
}
