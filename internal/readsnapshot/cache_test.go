package readsnapshot

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestSnapshotLifetimeAndInvalidation(t *testing.T) {
	var cache, peer Cache
	ctx := t.Context()
	now := time.Unix(1, 0)
	cache.now = func() time.Time { return now }
	inventory := NewKey[int]("inventory", "topology")
	ports := NewKey[int]("ports", "topology")
	config := NewKey[int]("config")
	calls := 0
	load := func(context.Context) (int, error) { calls++; return calls, nil }
	get := func(ctx context.Context, owner *Cache, key *Key[int], maxAge time.Duration, want int) {
		t.Helper()
		if got, err := Get(ctx, owner, key, maxAge, load); got != want || err != nil {
			t.Fatalf("read = %d, %v; want %d", got, err, want)
		}
	}
	first := Scope(ctx)
	get(first, &cache, inventory, time.Second, 1)
	get(first, &cache, inventory, time.Second, 1)
	get(first, &peer, inventory, 0, 2)
	get(first, &cache, ports, 0, 3)
	get(first, &cache, config, 0, 4)
	get(Scope(ctx), &cache, inventory, time.Second, 1)
	get(Scope(ctx), &cache, ports, 0, 5)
	now = now.Add(time.Second)
	get(Scope(ctx), &cache, inventory, time.Second, 6)
	get(first, &cache, inventory, time.Second, 1) // operation consistency
	get(Refresh(Scope(ctx)), &cache, inventory, time.Second, 7)
	get(Scope(ctx), &cache, inventory, time.Second, 7)
	cache.Invalidate("topology")
	get(first, &cache, inventory, time.Second, 8)
	get(first, &cache, ports, 0, 9)
	get(first, &cache, config, 0, 4)
	cache.Invalidate()
	get(first, &cache, config, 0, 10)
	get(Bypass(first), &cache, config, 0, 11)
	get(first, &cache, config, 0, 10)
	get(ctx, &cache, inventory, time.Second, 12) // no scope: verify live
}

func TestInvalidationRejectsInFlightRead(t *testing.T) {
	var c Cache
	key := NewKey[string]("config")
	ctx := Scope(t.Context())
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := Get(ctx, &c, key, time.Minute, func(context.Context) (string, error) {
			close(started)
			<-release
			return "stale", nil
		})
		done <- err
	}()
	<-started
	c.Invalidate("config")
	close(release)
	if err := <-done; !errors.Is(err, ErrInvalidated) {
		t.Fatalf("in-flight invalidation error = %v", err)
	}
	if got, err := Get(Scope(t.Context()), &c, key, time.Minute, func(context.Context) (string, error) { return "fresh", nil }); err != nil || got != "fresh" {
		t.Fatalf("next read = %q, %v", got, err)
	}
}

func TestConcurrentLoadAndFailedRefresh(t *testing.T) {
	var c Cache
	key := NewKey[int]("config")
	ctx := Scope(t.Context())
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	calls := 0
	var mu sync.Mutex
	load := func(context.Context) (int, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		once.Do(func() { close(started) })
		<-release
		return 1, nil
	}
	done := make(chan error, 2)
	for range 2 {
		go func() { _, err := Get(ctx, &c, key, time.Minute, load); done <- err }()
	}
	<-started
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("load count = %d", calls)
	}
	fresh := Refresh(Scope(t.Context()))
	fail := errors.New("native unavailable")
	if _, err := Get(fresh, &c, key, time.Minute, func(context.Context) (int, error) { return 0, fail }); !errors.Is(err, fail) {
		t.Fatalf("refresh error = %v", err)
	}
	if got, err := Get(Scope(t.Context()), &c, key, time.Minute, func(context.Context) (int, error) { return 2, nil }); err != nil || got != 2 {
		t.Fatalf("read after failed refresh = %d, %v", got, err)
	}
}
