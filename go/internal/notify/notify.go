package notify

import (
	"context"
	"sync"
	"time"
)

// Notifier is an in-process wake-up primitive for long-polling next_task calls.
type Notifier struct {
	mu      sync.Mutex
	waiters map[chan struct{}]struct{}
}

func New() *Notifier {
	return &Notifier{waiters: make(map[chan struct{}]struct{})}
}

func (n *Notifier) Notify() {
	n.mu.Lock()
	waiters := n.waiters
	n.waiters = make(map[chan struct{}]struct{})
	n.mu.Unlock()
	for ch := range waiters {
		close(ch)
	}
}

func (n *Notifier) Wait(ctx context.Context, timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	ch := make(chan struct{})
	n.mu.Lock()
	n.waiters[ch] = struct{}{}
	n.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
	case <-ctx.Done():
	case <-timer.C:
	}
	n.mu.Lock()
	if _, ok := n.waiters[ch]; ok {
		delete(n.waiters, ch)
	}
	n.mu.Unlock()
}
