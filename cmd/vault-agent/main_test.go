package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

type blockingWorker struct {
	started  chan struct{}
	finished chan error
}

func (w *blockingWorker) Run(ctx context.Context) {
	close(w.started)
	<-ctx.Done()
	w.finished <- ctx.Err()
}

func TestStartSyncWorker_CancelAndWait(t *testing.T) {
	worker := &blockingWorker{started: make(chan struct{}), finished: make(chan error, 1)}
	cancel, done := startSyncWorker(context.Background(), worker)

	select {
	case <-worker.started:
	case <-time.After(time.Second):
		t.Fatal("sync worker did not start")
	}
	cancel()

	waitCtx, waitCancel := context.WithTimeout(context.Background(), time.Second)
	defer waitCancel()
	if err := waitForSyncWorker(waitCtx, done); err != nil {
		t.Fatalf("waitForSyncWorker() error = %v", err)
	}
	select {
	case err := <-worker.finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("worker context error = %v, want context.Canceled", err)
		}
	default:
		t.Fatal("worker exited without reporting cancellation")
	}
}

func TestWaitForSyncWorker_DeadlineExceeded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	err := waitForSyncWorker(ctx, make(chan struct{}))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waitForSyncWorker() error = %v, want context.DeadlineExceeded", err)
	}
}
