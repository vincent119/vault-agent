package infra

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"vault-agent/internal/syncer/domain"
)

type scriptedSecretFetcher struct {
	mu      sync.Mutex
	calls   int
	results []map[string]string
	errors  []error
	fetch   func(context.Context, string, []string) (map[string]string, error)
}

func (f *scriptedSecretFetcher) FetchSecret(ctx context.Context, path string, keys []string) (map[string]string, error) {
	if f.fetch != nil {
		return f.fetch(ctx, path, keys)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	index := f.calls
	f.calls++
	var result map[string]string
	if index < len(f.results) {
		result = f.results[index]
	}
	if index < len(f.errors) {
		return result, f.errors[index]
	}
	return result, nil
}

func (f *scriptedSecretFetcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func testResilienceOptions() ResilienceOptions {
	return ResilienceOptions{
		Timeout:               time.Second,
		MaxAttempts:           3,
		InitialBackoff:        time.Millisecond,
		MaxBackoff:            4 * time.Millisecond,
		MaxConcurrentRequests: 1,
		MaxQueuedRequests:     1,
	}
}

func newTestResilientFetcher(t *testing.T, backend string, next domain.SecretFetcher, options ResilienceOptions) *ResilientSecretFetcher {
	t.Helper()
	fetcher, err := NewResilientSecretFetcher(backend, next, options)
	if err != nil {
		t.Fatalf("NewResilientSecretFetcher() error = %v", err)
	}
	t.Cleanup(fetcher.Shutdown)
	return fetcher
}

func TestResilientSecretFetcher_RetriesOnlyRetryableReads(t *testing.T) {
	next := &scriptedSecretFetcher{
		results: []map[string]string{nil, nil, {"key": "value"}},
		errors:  []error{domain.ErrSecretFetchRetryable, domain.ErrSecretFetchRetryable, nil},
	}
	fetcher := newTestResilientFetcher(t, "vault", next, testResilienceOptions())
	fetcher.sleep = func(context.Context, time.Duration) error { return nil }
	fetcher.jitter = func(delay time.Duration) time.Duration { return delay }

	result, err := fetcher.FetchSecret(t.Context(), "team/app", []string{"key"})
	if err != nil {
		t.Fatalf("FetchSecret() error = %v", err)
	}
	if result["key"] != "value" || next.callCount() != 3 {
		t.Fatalf("FetchSecret() result = %v, calls = %d, want success after 3 calls", result, next.callCount())
	}

	terminal := &scriptedSecretFetcher{errors: []error{domain.ErrSecretNotFound}}
	terminalFetcher := newTestResilientFetcher(t, "aws", terminal, testResilienceOptions())
	_, err = terminalFetcher.FetchSecret(t.Context(), "team/app", nil)
	if !errors.Is(err, domain.ErrSecretNotFound) || terminal.callCount() != 1 {
		t.Fatalf("terminal fetch error = %v, calls = %d, want one not-found attempt", err, terminal.callCount())
	}
}

func TestResilientSecretFetcher_QueueIsBounded(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	next := &scriptedSecretFetcher{fetch: func(ctx context.Context, _ string, _ []string) (map[string]string, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			return map[string]string{"key": "value"}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	options := testResilienceOptions()
	options.MaxQueuedRequests = 0
	fetcher := newTestResilientFetcher(t, "vault", next, options)

	firstDone := make(chan error, 1)
	go func() {
		_, err := fetcher.FetchSecret(t.Context(), "first", nil)
		firstDone <- err
	}()
	<-started

	_, err := fetcher.FetchSecret(t.Context(), "second", nil)
	if !errors.Is(err, domain.ErrSecretFetchOverloaded) {
		t.Fatalf("second fetch error = %v, want overload", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first fetch error = %v", err)
	}
}

func TestResilientSecretFetcher_CoalescesWithoutCachingAndClonesResults(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	next := &scriptedSecretFetcher{fetch: func(ctx context.Context, _ string, _ []string) (map[string]string, error) {
		nextCount := 0
		_ = nextCount
		once.Do(func() {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		return map[string]string{"key": "value"}, nil
	}}
	// fetch callback自行計數，避免scripted路徑被覆寫。
	var calls int
	var callsMu sync.Mutex
	original := next.fetch
	next.fetch = func(ctx context.Context, path string, keys []string) (map[string]string, error) {
		callsMu.Lock()
		calls++
		callsMu.Unlock()
		return original(ctx, path, keys)
	}
	fetcher := newTestResilientFetcher(t, "aws", next, testResilienceOptions())

	type response struct {
		result map[string]string
		err    error
	}
	responses := make(chan response, 2)
	go func() {
		result, err := fetcher.FetchSecret(t.Context(), "shared", []string{"b", "a"})
		responses <- response{result: result, err: err}
	}()
	<-started
	go func() {
		result, err := fetcher.FetchSecret(t.Context(), "shared", []string{"a", "a", "b"})
		responses <- response{result: result, err: err}
	}()
	waitForFlightWaiters(t, fetcher, 2)
	close(release)

	first := <-responses
	second := <-responses
	if first.err != nil || second.err != nil {
		t.Fatalf("shared fetch errors = %v, %v", first.err, second.err)
	}
	first.result["key"] = "changed"
	if second.result["key"] != "value" {
		t.Fatal("shared callers must receive independent result maps")
	}
	callsMu.Lock()
	sharedCalls := calls
	callsMu.Unlock()
	if sharedCalls != 1 {
		t.Fatalf("shared backend calls = %d, want 1", sharedCalls)
	}

	result, err := fetcher.FetchSecret(t.Context(), "shared", []string{"a", "b"})
	if err != nil || result["key"] != "value" {
		t.Fatalf("post-completion fetch result = %v, error = %v", result, err)
	}
	callsMu.Lock()
	defer callsMu.Unlock()
	if calls != 2 {
		t.Fatalf("post-completion backend calls = %d, want 2", calls)
	}
}

func TestResilientSecretFetcher_CancelsAfterLastWaiter(t *testing.T) {
	backendCanceled := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	next := &scriptedSecretFetcher{fetch: func(ctx context.Context, _ string, _ []string) (map[string]string, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		close(backendCanceled)
		return nil, ctx.Err()
	}}
	fetcher := newTestResilientFetcher(t, "vault", next, testResilienceOptions())

	firstCtx, cancelFirst := context.WithCancel(t.Context())
	secondCtx, cancelSecond := context.WithCancel(t.Context())
	firstDone := make(chan error, 1)
	secondDone := make(chan error, 1)
	go func() { _, err := fetcher.FetchSecret(firstCtx, "shared", nil); firstDone <- err }()
	<-started
	go func() { _, err := fetcher.FetchSecret(secondCtx, "shared", nil); secondDone <- err }()
	waitForFlightWaiters(t, fetcher, 2)

	cancelFirst()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("first waiter error = %v, want canceled", err)
	}
	select {
	case <-backendCanceled:
		t.Fatal("backend must remain active while another waiter exists")
	default:
	}

	cancelSecond()
	if err := <-secondDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("second waiter error = %v, want canceled", err)
	}
	select {
	case <-backendCanceled:
	case <-time.After(time.Second):
		t.Fatal("backend was not canceled after the last waiter left")
	}
}

func TestResilientSecretFetcher_TotalBudgetCancelsBackoff(t *testing.T) {
	next := &scriptedSecretFetcher{errors: []error{domain.ErrSecretFetchRetryable}}
	options := testResilienceOptions()
	fetcher := newTestResilientFetcher(t, "aws", next, options)
	var budgetCancel context.CancelFunc
	var gotTimeout time.Duration
	fetcher.withTimeout = func(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
		gotTimeout = timeout
		ctx, cancel := context.WithCancel(parent)
		budgetCancel = cancel
		return ctx, cancel
	}
	fetcher.sleep = func(ctx context.Context, _ time.Duration) error {
		budgetCancel()
		<-ctx.Done()
		return ctx.Err()
	}
	fetcher.jitter = func(delay time.Duration) time.Duration { return delay }

	_, err := fetcher.FetchSecret(t.Context(), "team/app", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("FetchSecret() error = %v, want canceled budget", err)
	}
	if calls := next.callCount(); calls != 1 {
		t.Fatalf("backend calls = %d, want 1 before budget expires", calls)
	}
	if gotTimeout != options.Timeout {
		t.Fatalf("operation timeout = %v, want %v", gotTimeout, options.Timeout)
	}
}

func TestResilientSecretFetcher_ShutdownCancelsActiveOperation(t *testing.T) {
	started := make(chan struct{})
	next := &scriptedSecretFetcher{fetch: func(ctx context.Context, _ string, _ []string) (map[string]string, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	fetcher := newTestResilientFetcher(t, "vault", next, testResilienceOptions())
	done := make(chan error, 1)
	go func() { _, err := fetcher.FetchSecret(t.Context(), "team/app", nil); done <- err }()
	<-started

	fetcher.Shutdown()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("FetchSecret() error = %v, want canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("active fetch did not stop after shutdown")
	}
	_, err := fetcher.FetchSecret(t.Context(), "after-shutdown", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("post-shutdown FetchSecret() error = %v, want canceled", err)
	}
}

func TestResilientSecretFetcher_BackendBulkheadsAreIndependent(t *testing.T) {
	vaultStarted := make(chan struct{})
	vaultRelease := make(chan struct{})
	vault := newTestResilientFetcher(t, "vault", &scriptedSecretFetcher{fetch: func(ctx context.Context, _ string, _ []string) (map[string]string, error) {
		close(vaultStarted)
		select {
		case <-vaultRelease:
			return map[string]string{"key": "vault"}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}, testResilienceOptions())
	aws := newTestResilientFetcher(t, "aws", &scriptedSecretFetcher{results: []map[string]string{{"key": "aws"}}}, testResilienceOptions())

	vaultDone := make(chan error, 1)
	go func() { _, err := vault.FetchSecret(t.Context(), "team/app", nil); vaultDone <- err }()
	<-vaultStarted
	result, err := aws.FetchSecret(t.Context(), "team/app", nil)
	if err != nil || result["key"] != "aws" {
		t.Fatalf("AWS fetch result = %v, error = %v", result, err)
	}
	close(vaultRelease)
	if err := <-vaultDone; err != nil {
		t.Fatalf("Vault fetch error = %v", err)
	}
}

func waitForFlightWaiters(t *testing.T, fetcher *ResilientSecretFetcher, want int) {
	t.Helper()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		fetcher.mu.Lock()
		got := 0
		for _, flight := range fetcher.flights {
			got = flight.waiters
			break
		}
		fetcher.mu.Unlock()
		if got == want {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("flight waiter count = %d, want %d", got, want)
		case <-ticker.C:
		}
	}
}
