package infra

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"vault-agent/internal/infra/metrics"
	"vault-agent/internal/syncer/domain"
)

// ResilienceOptions 定義單一backend的機密讀取韌性參數。
type ResilienceOptions struct {
	Timeout               time.Duration
	MaxAttempts           int
	InitialBackoff        time.Duration
	MaxBackoff            time.Duration
	MaxConcurrentRequests int
	MaxQueuedRequests     int
}

type fetchFlight struct {
	ctx       context.Context
	cancel    context.CancelFunc
	stopLink  func() bool
	done      chan struct{}
	waiters   int
	completed bool
	result    map[string]string
	err       error
}

// ResilientSecretFetcher 為單一backend提供總預算、重試、隔離與in-flight合併。
type ResilientSecretFetcher struct {
	backend string
	next    domain.SecretFetcher
	options ResilienceOptions

	lifecycle context.Context
	shutdown  context.CancelFunc
	stopOnce  sync.Once

	mu          sync.Mutex
	flights     map[[sha256.Size]byte]*fetchFlight
	active      chan struct{}
	queued      chan struct{}
	sleep       func(context.Context, time.Duration) error
	jitter      func(time.Duration) time.Duration
	withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

// NewResilientSecretFetcher 建立單一backend的韌性decorator。
func NewResilientSecretFetcher(backend string, next domain.SecretFetcher, options ResilienceOptions) (*ResilientSecretFetcher, error) {
	if backend != metrics.SecretFetchBackendVault && backend != metrics.SecretFetchBackendAWS {
		return nil, fmt.Errorf("unsupported secret fetch backend")
	}
	if next == nil {
		return nil, fmt.Errorf("secret fetcher is nil")
	}
	if options.Timeout <= 0 || options.MaxAttempts <= 0 || options.InitialBackoff <= 0 ||
		options.MaxBackoff <= 0 || options.InitialBackoff > options.MaxBackoff ||
		options.MaxConcurrentRequests <= 0 || options.MaxQueuedRequests < 0 {
		return nil, fmt.Errorf("invalid secret fetch resilience options")
	}
	lifecycle, cancel := context.WithCancel(context.Background())
	return &ResilientSecretFetcher{
		backend:     backend,
		next:        next,
		options:     options,
		lifecycle:   lifecycle,
		shutdown:    cancel,
		flights:     make(map[[sha256.Size]byte]*fetchFlight),
		active:      make(chan struct{}, options.MaxConcurrentRequests),
		queued:      make(chan struct{}, options.MaxQueuedRequests),
		sleep:       sleepWithContext,
		jitter:      fullJitter,
		withTimeout: context.WithTimeout,
	}, nil
}

// Shutdown 取消所有active、queued、backoff與in-flight operations，可重複呼叫。
func (r *ResilientSecretFetcher) Shutdown() {
	r.stopOnce.Do(r.shutdown)
}

// FetchSecret 執行有界且可取消的外部機密讀取。
func (r *ResilientSecretFetcher) FetchSecret(ctx context.Context, path string, keys []string) (map[string]string, error) {
	if err := r.lifecycle.Err(); err != nil {
		r.recordResult(err)
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		r.recordResult(err)
		return nil, err
	}

	identity := secretFetchIdentity(path, keys)
	flight, shared := r.joinOrCreateFlight(ctx, identity, path, keys)
	if shared {
		metrics.SecretFetchSharedTotal.WithLabelValues(r.backend).Inc()
	}

	select {
	case <-ctx.Done():
		r.releaseWaiter(flight)
		err := ctx.Err()
		r.recordResult(err)
		return nil, err
	case <-flight.done:
		r.releaseWaiter(flight)
		result := maps.Clone(flight.result)
		r.recordResult(flight.err)
		return result, flight.err
	}
}

func (r *ResilientSecretFetcher) joinOrCreateFlight(
	caller context.Context,
	identity [sha256.Size]byte,
	path string,
	keys []string,
) (*fetchFlight, bool) {
	r.mu.Lock()
	if existing, ok := r.flights[identity]; ok {
		existing.waiters++
		r.mu.Unlock()
		return existing, true
	}

	operationCtx, cancel := r.withTimeout(context.WithoutCancel(caller), r.options.Timeout)
	flight := &fetchFlight{
		ctx:     operationCtx,
		cancel:  cancel,
		done:    make(chan struct{}),
		waiters: 1,
	}
	flight.stopLink = context.AfterFunc(r.lifecycle, cancel)
	r.flights[identity] = flight
	r.mu.Unlock()

	operationKeys := slices.Clone(keys)
	go r.executeFlight(identity, flight, path, operationKeys)
	return flight, false
}

func (r *ResilientSecretFetcher) executeFlight(
	identity [sha256.Size]byte,
	flight *fetchFlight,
	path string,
	keys []string,
) {
	result, err := r.execute(flight.ctx, path, keys)

	r.mu.Lock()
	flight.result = result
	flight.err = err
	flight.completed = true
	if current, ok := r.flights[identity]; ok && current == flight {
		delete(r.flights, identity)
	}
	close(flight.done)
	r.mu.Unlock()
	flight.stopLink()
	flight.cancel()
}

func (r *ResilientSecretFetcher) releaseWaiter(flight *fetchFlight) {
	r.mu.Lock()
	if flight.waiters > 0 {
		flight.waiters--
	}
	shouldCancel := flight.waiters == 0 && !flight.completed
	r.mu.Unlock()
	if shouldCancel {
		flight.cancel()
	}
}

func (r *ResilientSecretFetcher) execute(ctx context.Context, path string, keys []string) (map[string]string, error) {
	release, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	for attempt := 1; attempt <= r.options.MaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result, fetchErr := r.next.FetchSecret(ctx, path, keys)
		if fetchErr == nil || !errors.Is(fetchErr, domain.ErrSecretFetchRetryable) {
			return result, fetchErr
		}
		if attempt == r.options.MaxAttempts {
			return nil, domain.ErrSecretFetchFailed
		}

		metrics.SecretFetchRetriesTotal.WithLabelValues(r.backend).Inc()
		delay := r.jitter(r.backoff(attempt))
		if err := r.sleep(ctx, delay); err != nil {
			return nil, err
		}
	}
	return nil, domain.ErrSecretFetchFailed
}

func (r *ResilientSecretFetcher) acquire(ctx context.Context) (func(), error) {
	select {
	case r.active <- struct{}{}:
		metrics.SecretFetchInflight.WithLabelValues(r.backend).Inc()
		return r.releaseActive, nil
	default:
	}

	select {
	case r.queued <- struct{}{}:
		metrics.SecretFetchQueueDepth.WithLabelValues(r.backend).Inc()
	default:
		return nil, domain.ErrSecretFetchOverloaded
	}

	select {
	case r.active <- struct{}{}:
		<-r.queued
		metrics.SecretFetchQueueDepth.WithLabelValues(r.backend).Dec()
		metrics.SecretFetchInflight.WithLabelValues(r.backend).Inc()
		return r.releaseActive, nil
	case <-ctx.Done():
		<-r.queued
		metrics.SecretFetchQueueDepth.WithLabelValues(r.backend).Dec()
		return nil, ctx.Err()
	}
}

func (r *ResilientSecretFetcher) releaseActive() {
	<-r.active
	metrics.SecretFetchInflight.WithLabelValues(r.backend).Dec()
}

func (r *ResilientSecretFetcher) backoff(attempt int) time.Duration {
	backoff := r.options.InitialBackoff
	for i := 1; i < attempt; i++ {
		if backoff >= r.options.MaxBackoff/2 {
			return r.options.MaxBackoff
		}
		backoff *= 2
	}
	if backoff > r.options.MaxBackoff {
		return r.options.MaxBackoff
	}
	return backoff
}

func (r *ResilientSecretFetcher) recordResult(err error) {
	result := metrics.SecretFetchResultFailed
	switch {
	case err == nil:
		result = metrics.SecretFetchResultSuccess
	case errors.Is(err, domain.ErrSecretNotFound):
		result = metrics.SecretFetchResultNotFound
	case errors.Is(err, domain.ErrSecretFetchOverloaded):
		result = metrics.SecretFetchResultOverloaded
	case errors.Is(err, context.DeadlineExceeded):
		result = metrics.SecretFetchResultTimeout
	case errors.Is(err, context.Canceled):
		result = metrics.SecretFetchResultCanceled
	}
	metrics.SecretFetchRequestsTotal.WithLabelValues(r.backend, result).Inc()
}

func secretFetchIdentity(path string, keys []string) [sha256.Size]byte {
	canonicalKeys := slices.Clone(keys)
	slices.Sort(canonicalKeys)
	canonicalKeys = slices.Compact(canonicalKeys)

	hasher := sha256.New()
	writeIdentityPart(hasher, []byte(path))
	if len(keys) == 0 {
		writeIdentityPart(hasher, []byte{0})
	} else {
		writeIdentityPart(hasher, []byte{1})
		for _, key := range canonicalKeys {
			writeIdentityPart(hasher, []byte(key))
		}
	}
	var identity [sha256.Size]byte
	copy(identity[:], hasher.Sum(nil))
	return identity
}

type identityWriter interface {
	Write([]byte) (int, error)
}

func writeIdentityPart(writer identityWriter, value []byte) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(value)))
	_, _ = writer.Write(size[:])
	_, _ = writer.Write(value)
}

func sleepWithContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func fullJitter(maximum time.Duration) time.Duration {
	if maximum <= 0 {
		return 0
	}
	return time.Duration(rand.Uint64N(uint64(maximum) + 1))
}
