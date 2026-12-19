// Package engine persists the authoritative SNMP engine identity and boot count.
package engine

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const engineMaximum = math.MaxInt32

// Lease owns the target's engine state lock. Keep it open until serving stops.
type Lease struct {
	state   engineState
	started time.Time
	release func() error
}

// OpenWithEnterprise exclusively locks a target and durably reserves its next
// engine boots value. The caller must supply its assigned IANA Private
// Enterprise Number. The existing local state directory must stay in place
// while the lease is open.
func OpenWithEnterprise(stateDir, targetID string, enterprise uint32) (*Lease, error) {
	if enterprise == 0 || enterprise > math.MaxInt32 {
		return nil, errors.New("engine state requires a positive 31-bit IANA enterprise number")
	}
	if stateDir == "" || !validTargetID(targetID) {
		return nil, errors.New("engine state requires a directory and a safe target ID")
	}
	dirPath, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(dirPath)
	if err != nil {
		return nil, fmt.Errorf("open engine state directory: %w", err)
	}
	var prefix enginePrefix
	binary.BigEndian.PutUint32(prefix[:4], enterprise|1<<31)
	prefix[4] = 5 // RFC 3411 administratively assigned octets.
	lease, err := acquire(dir, targetID, prefix)
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	return lease, nil
}

func acquire(dir *os.Root, targetID string, prefix enginePrefix) (*Lease, error) {
	if err := verifyDirectory(dir); err != nil {
		return nil, err
	}

	// Lowercase hex encodes case-sensitive IDs without filesystem case folding,
	// reserved Windows names, or path separators.
	targetKey := fmt.Sprintf("%x", targetID)
	base := "snmp-engine-" + targetKey
	lock, err := lockFile(dir, base+".lock")
	if err != nil {
		return nil, fmt.Errorf("acquire engine lease for %q: %w", targetID, err)
	}
	state, err := reserve(dir, base, targetKey, prefix)
	if err != nil {
		return nil, fmt.Errorf("reserve engine boots for %q: %w", targetID, errors.Join(err, lock.Close()))
	}
	return &Lease{
		state:   state,
		started: time.Now(),
		release: sync.OnceValue(func() error { return errors.Join(lock.Close(), dir.Close()) }),
	}, nil
}

// verifyDirectory also guards the absolute paths needed by Windows'
// write-through replacement and exclusive open.
func verifyDirectory(dir *os.Root) error {
	current, err := os.Lstat(dir.Name())
	if err != nil {
		return fmt.Errorf("inspect engine state directory: %w", err)
	}
	opened, err := dir.Stat(".")
	if err != nil {
		return fmt.Errorf("inspect opened engine state directory: %w", err)
	}
	if !current.IsDir() || !os.SameFile(current, opened) {
		return errors.New("engine state directory was replaced or is a link")
	}
	return nil
}

// ID returns a copy of the full binary engine ID, including the format prefix.
func (l *Lease) ID() []byte { return slices.Clone(l.state.id[:]) }

// Boots returns the boot count reserved for this lease.
func (l *Lease) Boots() uint32 { return l.state.boots }

// Time returns monotonic elapsed seconds since startup, capped at the SNMP maximum.
func (l *Lease) Time() uint32 {
	return uint32(min(time.Since(l.started)/time.Second, engineMaximum))
}

// Close releases the state lock. The lock file stays in place for the next startup.
func (l *Lease) Close() error { return l.release() }

func validTargetID(targetID string) bool {
	if len(targetID) == 0 || len(targetID) > 100 || targetID == "." || targetID == ".." {
		return false
	}
	for _, c := range targetID {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

func reserve(dir *os.Root, base, targetKey string, prefix enginePrefix) (engineState, error) {
	statePath, pendingPath := base+".state", base+".pending"
	state, err := load(dir, statePath, targetKey, prefix)
	if err != nil {
		return engineState{}, fmt.Errorf("read committed state: %w", err)
	}
	pending, err := load(dir, pendingPath, targetKey, prefix)
	if err != nil {
		return engineState{}, fmt.Errorf("read pending reservation: %w", err)
	}

	switch {
	case state.boots == 0 && pending.boots == 0:
		copy(pending.id[:], prefix[:])
		rand.Read(pending.id[len(prefix):])
	case pending.boots == 0 || pending.boots < state.boots || pending.boots-state.boots > 1 ||
		(state.boots != 0 && state.id != pending.id):
		return engineState{}, errors.New("committed engine state and pending reservation disagree")
	case pending.boots >= engineMaximum-1:
		// The maximum itself is an exhaustion sentinel, not a usable boot count.
		return engineState{}, errors.New("SNMP engine boots exhausted")
	case pending.boots > state.boots:
		// A previous publication was interrupted. Commit its reservation before
		// replacing the pending file; this startup must use the following count.
		if err := persist(dir, statePath, targetKey, pending); err != nil {
			return engineState{}, fmt.Errorf("recover previous reservation: %w", err)
		}
	default:
		// A matching committed file could be visible after a failed directory
		// sync. Make it durable before replacing the pending copy.
		if err := syncDirectory(dir); err != nil {
			return engineState{}, fmt.Errorf("sync existing engine state: %w", err)
		}
	}

	pending.boots++
	if err := persist(dir, pendingPath, targetKey, pending); err != nil {
		return engineState{}, fmt.Errorf("persist pending reservation: %w", err)
	}
	if err := persist(dir, statePath, targetKey, pending); err != nil {
		return engineState{}, fmt.Errorf("publish reserved engine state: %w", err)
	}
	return pending, nil
}
