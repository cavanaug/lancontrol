// Package readsnapshot shares validated, non-secret driver data within a
// read-only operation. A driver may explicitly opt a data group into reuse
// between operations on the same authenticated connection.
package readsnapshot

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// ErrInvalidated means a refresh overlapped an invalidation. The caller may
// start a new read; a result from the old generation is never published.
var ErrInvalidated = errors.New("device snapshot invalidated during read; retry the read")

type group struct{ tags []string }

// Key identifies one typed, immutable data group. Tags can be shared by
// several groups when a device change affects them together.
type Key[T any] struct{ group group }

func NewKey[T any](name string, dependencies ...string) *Key[T] {
	return &Key[T]{group: group{tags: append([]string{name}, dependencies...)}}
}

type value[T any] struct{ data T }

type entry struct {
	generation *generation
	done       chan struct{}
	result     any
	err        error
}

type generation struct {
	sequence uint64
	value    any
	loaded   time.Time
}

// Cache is zero-value ready. Own one per connection (not per hostname), and
// invalidate it on transport replacement. Do not copy it after first use.
type Cache struct {
	mu     sync.Mutex
	groups map[*group]*generation
	now    func() time.Time // test clock; set only before use
}

type scopeKey struct{}

type scope struct {
	mu      sync.Mutex // lock after Cache.mu when both are needed
	entries map[lookup]*entry
	refresh bool
	bypass  bool
}

type lookup struct {
	cache *Cache
	group *group
}

// Scope starts a new read operation, independent of any parent snapshot.
// An explicit bypass stays in effect in child contexts.
func Scope(ctx context.Context) context.Context {
	if existing, _ := ctx.Value(scopeKey{}).(*scope); existing != nil && existing.bypass {
		return ctx
	}
	return context.WithValue(ctx, scopeKey{}, &scope{entries: make(map[lookup]*entry)})
}

// Ensure preserves a caller's operation, or starts one for a standalone view.
func Ensure(ctx context.Context) context.Context {
	if ctx.Value(scopeKey{}) != nil {
		return ctx
	}
	return Scope(ctx)
}

// Refresh starts a new operation that samples each requested group once from
// the device, even if the connection has an unexpired snapshot. A successful
// refresh replaces the reusable snapshot; a failed refresh leaves none.
func Refresh(ctx context.Context) context.Context {
	if existing, _ := ctx.Value(scopeKey{}).(*scope); existing != nil && existing.bypass {
		return ctx
	}
	return context.WithValue(ctx, scopeKey{}, &scope{refresh: true, entries: make(map[lookup]*entry)})
}

// Bypass forces live reads without sharing or publishing results. Use it at
// write, reconnect and independent verification boundaries.
func Bypass(ctx context.Context) context.Context {
	return context.WithValue(ctx, scopeKey{}, &scope{bypass: true})
}

// Invalidate discards groups matching any supplied tag, or every group if no
// tags are supplied. Existing operations also lose those groups. Call it
// after a change is attempted, even if its result is uncertain.
func (c *Cache) Invalidate(tags ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(tags) == 0 {
		clear(c.groups)
		return
	}
	for key := range c.groups {
		for _, tag := range tags {
			if slices.Contains(key.tags, tag) {
				delete(c.groups, key)
				break
			}
		}
	}
}

// Get returns a single validated sample within an operation. A positive
// maxAge also allows reuse across operations; zero is operation-only and
// negative disables caching. Without a read scope the loader always runs.
// Load must not recursively request this same key. Cached data must not be
// mutated by consumers and must not contain credentials or raw native replies.
func Get[T any](ctx context.Context, c *Cache, key *Key[T], maxAge time.Duration, load func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	operation, _ := ctx.Value(scopeKey{}).(*scope)
	if operation == nil || operation.bypass || maxAge < 0 {
		return load(ctx)
	}

	k := lookup{c, &key.group}
	c.mu.Lock()
	g := c.groups[k.group]
	if g == nil {
		g = &generation{}
		if c.groups == nil {
			c.groups = make(map[*group]*generation)
		}
		c.groups[k.group] = g
	}
	operation.mu.Lock()
	if item := operation.entries[k]; item != nil && item.generation == g {
		operation.mu.Unlock()
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-item.done:
		}
		c.mu.Lock()
		valid := c.groups[k.group] == g
		c.mu.Unlock()
		if !valid {
			return zero, ErrInvalidated
		}
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if item.err != nil {
			return zero, item.err
		}
		return item.result.(value[T]).data, nil
	}
	item := &entry{generation: g, done: make(chan struct{})}
	operation.entries[k] = item
	operation.mu.Unlock()
	if maxAge > 0 && !operation.refresh && g.value != nil && c.clock().Sub(g.loaded) < maxAge {
		item.result = g.value
		close(item.done)
		c.mu.Unlock()
		return item.result.(value[T]).data, nil
	}
	g.sequence++
	sequence := g.sequence
	if maxAge > 0 {
		g.value = nil
	}
	c.mu.Unlock()

	data, err := load(ctx)
	if err == nil {
		err = ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.groups[k.group] != g {
		err = ErrInvalidated
	}
	item.err = err
	if err == nil {
		item.result = value[T]{data}
		if maxAge > 0 && g.sequence == sequence {
			g.value, g.loaded = item.result, c.clock()
		}
	}
	close(item.done)
	if err != nil {
		return zero, err
	}
	return data, nil
}

func (c *Cache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
