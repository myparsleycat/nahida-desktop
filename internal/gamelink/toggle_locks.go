package gamelink

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"nahida.live/desktop/internal/platform"
)

// Published snapshots are immutable. A failed refresh keeps the last confirmed paths.
type ToggleLockSnapshot struct {
	Directories     []string
	ReceiveSequence uint64
	Failed          bool
}

type connectionLocks struct {
	snapshot atomic.Pointer[ToggleLockSnapshot]
	changed  chan struct{}
	dirty    atomic.Bool
	reloaded atomic.Bool
	read     singleflight.Group
}

func (c *Conn) signalLocks() {
	select {
	case c.locks.changed <- struct{}{}:
	default:
	}
}

func (c *Conn) invalidateLocks() {
	if c.locks.changed != nil {
		c.locks.dirty.Store(true)
		c.signalLocks()
	}
}

func (c *Conn) requestLocks(ctx context.Context) (Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := c.locks.read.DoChan("locks", func() (any, error) {
		// A caller closing its window must not cancel another reader's refresh.
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		c.locks.dirty.Store(false)
		before := c.locks.snapshot.Load()
		reply, err := c.request(readCtx, GetToggleLocks{})
		if err == nil {
			if locks, ok := reply.(ToggleLocks); ok {
				return locks, nil
			}
			err = fmt.Errorf("get toggle locks: unexpected reply %T", reply)
		}
		failed := &ToggleLockSnapshot{Failed: true}
		if before != nil {
			failed.Directories, failed.ReceiveSequence = before.Directories, before.ReceiveSequence
		}
		if c.locks.snapshot.CompareAndSwap(before, failed) {
			c.signalLocks()
		}
		return nil, err
	})
	select {
	case r := <-result:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.(ToggleLocks), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *Conn) receiveLocks(reply ToggleLocks, sequence uint64) {
	if before := c.locks.snapshot.Load(); before != nil && !before.Failed &&
		slices.Equal(before.Directories, reply.Directories) {
		return
	}
	c.locks.snapshot.Store(&ToggleLockSnapshot{Directories: slices.Clone(reply.Directories), ReceiveSequence: sequence})
	c.signalLocks()
}

func (c *Conn) receiveLockChange(reply ToggleLockApplied, sequence uint64) {
	before := c.locks.snapshot.Load()
	if before == nil || before.Failed {
		c.invalidateLocks()
		return
	}
	paths := slices.Clone(before.Directories)
	index := slices.IndexFunc(paths, func(path string) bool {
		return platform.SamePathFold(path, reply.Directory)
	})
	if reply.Locked && index < 0 {
		paths = append(paths, reply.Directory)
	} else if !reply.Locked && index >= 0 {
		paths = slices.Delete(paths, index, index+1)
	} else {
		return
	}
	c.locks.snapshot.Store(&ToggleLockSnapshot{Directories: paths, ReceiveSequence: sequence})
	c.signalLocks()
}
