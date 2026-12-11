// Package serverjob keeps a cleanup apart from the other jobs on a
// server. A backup may stop containers for a while, a restore stops the
// containers of its volume, and a Compose action pulls images and makes
// containers: a cleanup that ran meanwhile could remove what they stopped
// or have not started yet. A cleanup runs on a server only while nothing
// else does there, and nothing else starts while it runs. The other jobs
// may run together, as before.
package serverjob

import (
	"context"
	"sync"

	"github.com/google/uuid"
)

// Locks says which servers a cleanup or another job runs on. A nil
// *Locks lets every job start.
type Locks struct {
	mu sync.Mutex
	// cleaning holds the servers a cleanup runs on. The channel is closed
	// when it ends.
	cleaning map[uuid.UUID]chan struct{}
	// others counts the other jobs that run on each server.
	others map[uuid.UUID]int
}

// New returns Locks with nothing running.
func New() *Locks {
	return &Locks{cleaning: map[uuid.UUID]chan struct{}{}, others: map[uuid.UUID]int{}}
}

// StartCleanup marks a cleanup as running on a server. It is false while
// a cleanup or another job runs there. Call done when it ends.
func (l *Locks) StartCleanup(serverID uuid.UUID) (done func(), isStarted bool) {
	if l == nil {
		return func() {}, true
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, isCleaning := l.cleaning[serverID]; isCleaning || l.others[serverID] > 0 {
		return nil, false
	}

	ended := make(chan struct{})
	l.cleaning[serverID] = ended

	return sync.OnceFunc(func() {
		l.mu.Lock()
		delete(l.cleaning, serverID)
		l.mu.Unlock()
		close(ended)
	}), true
}

// Start marks another job as running on a server. It is false while a
// cleanup runs there. Call done when it ends.
func (l *Locks) Start(serverID uuid.UUID) (done func(), isStarted bool) {
	if l == nil {
		return func() {}, true
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, isCleaning := l.cleaning[serverID]; isCleaning {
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

// WaitStart is Start that waits for a cleanup on the server to end
// first. It returns ctx's error when ctx ends before.
func (l *Locks) WaitStart(ctx context.Context, serverID uuid.UUID) (done func(), err error) {
	for {
		if done, isStarted := l.Start(serverID); isStarted {
			return done, nil
		}

		l.mu.Lock()
		ended, isCleaning := l.cleaning[serverID]
		l.mu.Unlock()

		if !isCleaning {
			continue
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ended:
		}
	}
}

// IsBusy reports whether a cleanup could not start on a server now.
func (l *Locks) IsBusy(serverID uuid.UUID) bool {
	if l == nil {
		return false
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	_, isCleaning := l.cleaning[serverID]

	return isCleaning || l.others[serverID] > 0
}
