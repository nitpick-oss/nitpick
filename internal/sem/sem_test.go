package sem

import (
	"context"
	"testing"
)

func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// A select with two ready cases picks one at random, so a free slot has to be refused
// every time when the context is already done, and not about half of them.
func TestASlotIsNeverGrantedToACancelledContext(t *testing.T) {
	s := make(chan struct{}, 1)
	for i := range 2000 {
		release, err := Acquire(cancelled(), s)
		if err == nil || release != nil {
			t.Fatalf("attempt %d: a cancelled context was granted a slot", i)
		}
		if len(s) != 0 {
			t.Fatalf("attempt %d: a refused request left the slot held", i)
		}
	}
}

func TestALiveContextGetsASlotAndGivingItBackFreesIt(t *testing.T) {
	s := make(chan struct{}, 1)
	release, err := Acquire(context.Background(), s)
	if err != nil || release == nil || len(s) != 1 {
		t.Fatalf("release = %v, err = %v, held = %d, want a held slot", release != nil, err, len(s))
	}
	release()
	if len(s) != 0 {
		t.Errorf("the slot is still held after it was given back")
	}
}

func TestAContextCancelledWhileWaitingForASlotReturnsItsError(t *testing.T) {
	s := make(chan struct{}, 1)
	s <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := Acquire(ctx, s); done <- err }()
	cancel()
	if err := <-done; err == nil {
		t.Error("a request that was waiting when its context ended was granted a slot")
	}
}
