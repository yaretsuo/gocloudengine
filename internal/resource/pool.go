package resource

import (
	"context"
	"fmt"
)

// Pool bounds both running work and all admitted waiters. Context never
// interrupts fn once it starts; the slot is held until fn actually returns.
type Pool struct{ slots, admitted chan struct{} }

func NewPool(slots, queue int) (*Pool, error) {
	if slots < 1 || slots > 16 || queue < 0 || queue > 1024 {
		return nil, fmt.Errorf("invalid password pool limits")
	}
	return &Pool{slots: make(chan struct{}, slots), admitted: make(chan struct{}, slots+queue)}, nil
}

func (p *Pool) Do(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case p.admitted <- struct{}{}:
	default:
		return Denied("argon_queue")
	}
	defer func() { <-p.admitted }()
	select {
	case p.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-p.slots }()
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn()
}

func (p *Pool) Snapshot() (active, waiting int) {
	active = len(p.slots)
	// These are observational reads: a completing call can leave between them.
	waiting = max(0, len(p.admitted)-active)
	return
}
