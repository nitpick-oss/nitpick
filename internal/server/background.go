package server

import (
	"context"
	"sync"
	"time"

	"github.com/nitpick-oss/nitpick/internal/sem"
)

const (
	// maxBackgroundWaiting bounds the jobs started and not finished. Past it a job is
	// dropped, so a slow mail server cannot pile up goroutines.
	maxBackgroundWaiting = 64
	// maxBackgroundRunning bounds how many of those hold a mail or database connection.
	maxBackgroundRunning = 4
	backgroundTimeout    = time.Minute
)

// background runs work a request starts and does not wait for. It holds a goroutine only
// while there is a job, so a server nobody closes leaks none.
type background struct {
	ctx     context.Context
	cancel  context.CancelFunc
	waiting chan struct{}
	running chan struct{}

	mu     sync.Mutex // orders jobs.Add before the Wait in close
	closed bool
	jobs   sync.WaitGroup
}

func newBackground() *background {
	ctx, cancel := context.WithCancel(context.Background())
	return &background{
		ctx: ctx, cancel: cancel,
		waiting: make(chan struct{}, maxBackgroundWaiting),
		running: make(chan struct{}, maxBackgroundRunning),
	}
}

// start runs job on its own context, and reports false when it was dropped.
func (b *background) start(job func(ctx context.Context)) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	select {
	case b.waiting <- struct{}{}:
	default:
		return false
	}
	b.jobs.Add(1)
	go func() {
		defer b.jobs.Done()
		defer func() { <-b.waiting }()
		release, err := sem.Acquire(b.ctx, b.running)
		if err != nil {
			return
		}
		defer release()
		ctx, cancel := context.WithTimeout(b.ctx, backgroundTimeout)
		defer cancel()
		job(ctx)
	}()
	return true
}

func (b *background) close(ctx context.Context) error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	defer b.cancel()
	done := make(chan struct{})
	go func() {
		b.jobs.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
