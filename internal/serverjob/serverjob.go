// Package serverjob keeps jobs on one server apart when they would undo
// each other's work.
//
// A cleanup could remove what another job stopped or has not started yet,
// so it runs only while nothing else does on the server, and nothing else
// starts while it runs. A job that stops containers for a while, a backup
// in "stop" mode or a restore that replaces a volume, is kept apart from
// Compose actions the same way: a deploy meanwhile would start the
// containers again while their volume is copied or written. Other jobs,
// such as a Compose action and a backup of running containers, may run
// together.
package serverjob

import (
	"context"
	"sync"

	"github.com/google/uuid"
)

// Kind is what holds a server alone.
type Kind int

// The kinds of jobs that hold a server alone. None is no such job.
const (
	None Kind = iota
	Cleanup
	Stopping
)

// Locks says which jobs run on which servers. A nil *Locks lets every job
// start.
type Locks struct {
	mu sync.Mutex
	// alone holds the servers a cleanup or a stopping job runs on. The
	// channel is closed when it ends.
	alone map[uuid.UUID]holder
	// others counts the other jobs that run on each server.
	others map[uuid.UUID]int
}

type holder struct {
	kind  Kind
	ended chan struct{}
}

// New returns Locks with nothing running.
func New() *Locks {
	return &Locks{alone: map[uuid.UUID]holder{}, others: map[uuid.UUID]int{}}
}

// StartCleanup marks a cleanup as running on a server. It is false while
// any other job runs there. Call done when it ends.
func (l *Locks) StartCleanup(serverID uuid.UUID) (done func(), isStarted bool) {
	return l.startAlone(serverID, Cleanup)
}

// StartStopping marks a job that stops containers as running on a server.
// It is false while any other job runs there. Call done when it ends.
func (l *Locks) StartStopping(serverID uuid.UUID) (done func(), isStarted bool) {
	return l.startAlone(serverID, Stopping)
}

func (l *Locks) startAlone(serverID uuid.UUID, kind Kind) (done func(), isStarted bool) {
	if l == nil {
		return func() {}, true
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, isHeld := l.alone[serverID]; isHeld || l.others[serverID] > 0 {
		return nil, false
	}

	ended := make(chan struct{})
	l.alone[serverID] = holder{kind: kind, ended: ended}

	return sync.OnceFunc(func() {
		l.mu.Lock()
		delete(l.alone, serverID)
		l.mu.Unlock()
		close(ended)
	}), true
}

// Start marks another job as running on a server. It is false while a
// cleanup or a stopping job runs there; HeldBy says which. Call done when
// it ends.
func (l *Locks) Start(serverID uuid.UUID) (done func(), isStarted bool) {
	if l == nil {
		return func() {}, true
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, isHeld := l.alone[serverID]; isHeld {
		return nil, false
	}

	l.others[serverID]++

	return sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()

		if l.others[serverID]--; l.others[serverID] <= 0 {
			delete(l.others, serverID)
		}
	}), true
}

// WaitStart is Start that waits for a cleanup or a stopping job on the
// server to end first. It returns ctx's error when ctx ends before.
func (l *Locks) WaitStart(ctx context.Context, serverID uuid.UUID) (done func(), err error) {
	for {
		if done, isStarted := l.Start(serverID); isStarted {
			return done, nil
		}

		l.mu.Lock()
		held, isHeld := l.alone[serverID]
		l.mu.Unlock()

		if !isHeld {
			continue
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-held.ended:
		}
	}
}

// HeldBy says which job holds a server alone, or None.
func (l *Locks) HeldBy(serverID uuid.UUID) Kind {
	if l == nil {
		return None
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	return l.alone[serverID].kind
}

// IsBusy reports whether a cleanup could not start on a server now.
func (l *Locks) IsBusy(serverID uuid.UUID) bool {
	if l == nil {
		return false
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	_, isHeld := l.alone[serverID]

	return isHeld || l.others[serverID] > 0
}
