package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func readinessStatus(t *testing.T, readiness http.Handler) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	readiness.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return recorder.Code
}

func TestReadinessHandler_TransitionsToNotReady(t *testing.T) {
	readiness := newReadinessState()
	if got := readinessStatus(t, readiness); got != http.StatusOK {
		t.Fatalf("initial readiness status = %d, want %d", got, http.StatusOK)
	}

	readiness.markNotReady()
	if got := readinessStatus(t, readiness); got != http.StatusServiceUnavailable {
		t.Fatalf("shutdown readiness status = %d, want %d", got, http.StatusServiceUnavailable)
	}
}

func TestWaitForTermination_ContextMarksNotReady(t *testing.T) {
	readiness := newReadinessState()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := waitForTermination(ctx, make(chan error), readiness); err != nil {
		t.Fatalf("waitForTermination() error = %v", err)
	}
	if got := readinessStatus(t, readiness); got != http.StatusServiceUnavailable {
		t.Fatalf("readiness status = %d, want %d", got, http.StatusServiceUnavailable)
	}
}

func TestWaitForTermination_ServerErrorMarksNotReady(t *testing.T) {
	readiness := newReadinessState()
	wantErr := errors.New("server failed")
	errCh := make(chan error, 1)
	errCh <- wantErr

	err := waitForTermination(context.Background(), errCh, readiness)
	if !errors.Is(err, wantErr) {
		t.Fatalf("waitForTermination() error = %v, want %v", err, wantErr)
	}
	if got := readinessStatus(t, readiness); got != http.StatusServiceUnavailable {
		t.Fatalf("readiness status = %d, want %d", got, http.StatusServiceUnavailable)
	}
}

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
