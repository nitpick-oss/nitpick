// Package sem bounds concurrency with a channel semaphore that a finished request cannot take a slot from.
package sem

import "context"

// Acquire waits for a slot on sem and returns the function that gives it back. When the
// context is done it returns the context's error and holds no slot.
//
// A select over the semaphore and ctx.Done() is not enough: when a slot frees after the run
// was cancelled both cases are ready and Go picks one at random, so about half the work
// queued behind a cancelled run took a slot and carried on. The context is read again once
// the slot is held. Every place that bounds concurrency with a semaphore goes through here
// so that a new one cannot leave the second check out.
func Acquire(ctx context.Context, sem chan struct{}) (release func(), err error) {
	select {
	case sem <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-sem
			return nil, err
		}
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
