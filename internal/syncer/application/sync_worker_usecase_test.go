package application

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"

	"vault-agent/internal/infra/metrics"
	"vault-agent/internal/syncer/domain"
)

// syncMockFetcher 是 domain.SecretFetcher 的測試替身（避免與 mutate test 的 mockFetcher 衝突）。
type syncMockFetcher struct {
	data    map[string]string
	err     error
	calls   int
	onFetch func()
}

func counterValue(t *testing.T, counter prometheus.Counter) float64 {
	t.Helper()
	metric := &dto.Metric{}
	if err := counter.Write(metric); err != nil {
		t.Fatalf("write counter metric: %v", err)
	}
	return metric.GetCounter().GetValue()
}

func (s *syncMockFetcher) FetchSecret(_ context.Context, _ string, _ []string) (map[string]string, error) {
	s.calls++
	if s.onFetch != nil {
		s.onFetch()
	}
	return s.data, s.err
}

func TestSyncWorker_UnauthorizedReferenceDoesNotFetchOrUpdate(t *testing.T) {
	fetcher := &syncMockFetcher{data: map[string]string{"KEY": "value"}}
	recorder := &recordingAuthorizationRecorder{}
	repo := &mockK8sRepo{secrets: []corev1.Secret{{ObjectMeta: metav1.ObjectMeta{
		Name: "secret", Namespace: "team-a", Annotations: map[string]string{
			domain.AnnotationPath: "teams/team-b/db", domain.AnnotationBackend: "vault",
		},
	}}}}
	policy := &domain.Policy{Version: "v1", SyncRules: []domain.PolicyRule{{
		ID: "team-a", Namespaces: []string{"team-a"}, Resources: []domain.ResourceRule{{Backend: "vault", PathPrefixes: []string{"teams/team-a/"}}},
	}}}
	w := NewSyncWorkerUseCase(map[string]domain.SecretFetcher{"vault": fetcher}, repo, "", time.Second,
		AuthorizationOptions{Enabled: true, Authorizer: domain.NewPolicyAuthorizer(policy), Recorder: recorder})
	w.syncOnce(context.Background())
	if fetcher.calls != 0 || repo.getCalls != 0 || len(repo.updated) != 0 {
		t.Fatalf("unauthorized sync must not fetch, get, or update: fetch=%d get=%d update=%d", fetcher.calls, repo.getCalls, len(repo.updated))
	}
	if len(recorder.observations) != 1 || recorder.observations[0].Decision != AuthorizationDecisionDeny {
		t.Fatalf("authorization observations = %+v, want one denial", recorder.observations)
	}
}

func TestSyncWorker_AuthorizationObservationOrderAndControlStates(t *testing.T) {
	secret := managedSecret("teams/team-a/database", "1")
	secret.Namespace = "team-a"
	policy := &domain.Policy{Version: "v1", SyncRules: []domain.PolicyRule{{
		ID: "allow", Namespaces: []string{"team-a"},
		Resources: []domain.ResourceRule{{Backend: "vault", PathPrefixes: []string{"teams/team-a/"}}},
	}}}

	t.Run("allow is recorded before fetch", func(t *testing.T) {
		events := []string{}
		recorder := &recordingAuthorizationRecorder{events: &events}
		fetcher := &syncMockFetcher{data: map[string]string{"KEY": "value"}, onFetch: func() { events = append(events, "fetch") }}
		repo := &mockK8sRepo{}
		worker := NewSyncWorkerUseCase(map[string]domain.SecretFetcher{"vault": fetcher}, repo, "", time.Second,
			AuthorizationOptions{Enabled: true, Authorizer: domain.NewPolicyAuthorizer(policy), Recorder: recorder})
		if err := worker.syncSecret(context.Background(), secret.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(events, []string{"authorization", "fetch"}) {
			t.Fatalf("event order = %v, want authorization before fetch", events)
		}
	})

	t.Run("nil authorizer denies without fetch", func(t *testing.T) {
		recorder := &recordingAuthorizationRecorder{}
		fetcher := &syncMockFetcher{}
		worker := NewSyncWorkerUseCase(map[string]domain.SecretFetcher{"vault": fetcher}, &mockK8sRepo{}, "", time.Second,
			AuthorizationOptions{Enabled: true, Recorder: recorder})
		err := worker.syncSecret(context.Background(), secret.DeepCopy())
		if !errors.Is(err, ErrAuthorizationNotInitialized) || fetcher.calls != 0 {
			t.Fatalf("syncSecret() error/fetch calls = %v/%d, want not initialized/0", err, fetcher.calls)
		}
		if len(recorder.observations) != 1 || recorder.observations[0].Reason != AuthorizationReasonNotInitialized {
			t.Fatalf("authorization observations = %+v, want one not_initialized denial", recorder.observations)
		}
	})

	t.Run("disabled authorization records bypass", func(t *testing.T) {
		recorder := &recordingAuthorizationRecorder{}
		fetcher := &syncMockFetcher{data: map[string]string{"KEY": "value"}}
		worker := NewSyncWorkerUseCase(map[string]domain.SecretFetcher{"vault": fetcher}, &mockK8sRepo{}, "", time.Second,
			AuthorizationOptions{Recorder: recorder})
		if err := worker.syncSecret(context.Background(), secret.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		if len(recorder.observations) != 1 || recorder.observations[0].Decision != AuthorizationDecisionBypass {
			t.Fatalf("authorization observations = %+v, want one bypass", recorder.observations)
		}
	})
}

func TestSyncSecret_RedactsRawFetchError(t *testing.T) {
	marker := "customer/production/database"
	fetcher := &syncMockFetcher{err: errors.New(marker)}
	worker := NewSyncWorkerUseCase(map[string]domain.SecretFetcher{"vault": fetcher}, &mockK8sRepo{}, "", time.Second)
	err := worker.syncSecret(context.Background(), managedSecret(marker, "1"))
	if !errors.Is(err, domain.ErrSecretFetchFailed) || strings.Contains(err.Error(), marker) {
		t.Fatalf("syncSecret() error = %v, want redacted secret fetch failure", err)
	}
}

func TestSyncWorker_CrossNamespaceReferenceDoesNotFetchOrUpdate(t *testing.T) {
	policy := &domain.Policy{Version: "v1", SyncRules: []domain.PolicyRule{{
		ID:             "tenant-sync",
		NamespaceGlobs: []string{"team-*"},
		Resources: []domain.ResourceRule{{
			Backend:             "vault",
			PathPrefixTemplates: []string{"teams/{{namespace}}/"},
		}},
	}}}
	authorization := AuthorizationOptions{Enabled: true, Authorizer: domain.NewPolicyAuthorizer(policy)}

	t.Run("cross-namespace path is denied without side effects", func(t *testing.T) {
		fetcher := &syncMockFetcher{data: map[string]string{"KEY": "new"}}
		repo := &mockK8sRepo{secrets: []corev1.Secret{{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "database",
				Namespace: "team-a",
				Annotations: map[string]string{
					domain.AnnotationPath:    "teams/team-b/database",
					domain.AnnotationBackend: "vault",
				},
			},
			Data: map[string][]byte{"KEY": []byte("current")},
		}}}
		original := repo.secrets[0].DeepCopy()
		w := NewSyncWorkerUseCase(
			map[string]domain.SecretFetcher{"vault": fetcher},
			repo,
			"",
			time.Second,
			authorization,
		)

		w.syncOnce(context.Background())

		if fetcher.calls != 0 {
			t.Fatalf("fetch calls after cross-namespace denial = %d, want 0", fetcher.calls)
		}
		if len(repo.updated) != 0 {
			t.Fatalf("UpdateSecret calls after cross-namespace denial = %d, want 0", len(repo.updated))
		}
		if repo.getCalls != 0 {
			t.Fatalf("GetSecret calls after cross-namespace denial = %d, want 0", repo.getCalls)
		}
		if !maps.EqualFunc(repo.secrets[0].Data, original.Data, bytes.Equal) {
			t.Fatalf("original data must remain unchanged after cross-namespace denial, got %v", repo.secrets[0].Data)
		}
	})

	t.Run("same-namespace path is allowed and synchronized", func(t *testing.T) {
		fetcher := &syncMockFetcher{data: map[string]string{"KEY": "new"}}
		repo := &mockK8sRepo{secrets: []corev1.Secret{{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "database",
				Namespace: "team-a",
				Annotations: map[string]string{
					domain.AnnotationPath:    "teams/team-a/database",
					domain.AnnotationBackend: "vault",
				},
			},
			Data: map[string][]byte{"KEY": []byte("old")},
		}}}
		w := NewSyncWorkerUseCase(
			map[string]domain.SecretFetcher{"vault": fetcher},
			repo,
			"",
			time.Second,
			authorization,
		)

		w.syncOnce(context.Background())

		if fetcher.calls != 1 {
			t.Fatalf("fetch calls after same-namespace authorization = %d, want 1", fetcher.calls)
		}
		if len(repo.updated) != 1 || string(repo.updated[0].Data["KEY"]) != "new" {
			t.Fatalf("same-namespace synchronization updates = %d, want 1", len(repo.updated))
		}
	})
}

// mockK8sRepo 是 K8sSecretRepo 的測試替身，記錄所有 UpdateSecret 呼叫。
type mockK8sRepo struct {
	secrets   []corev1.Secret
	listErr   error
	latest    *corev1.Secret
	getErr    error
	getCalls  int
	updated   []*corev1.Secret
	updateErr error
}

type conflictRetryRepo struct {
	mu           sync.Mutex
	latest       *corev1.Secret
	getErr       error
	updateErrs   []error
	getCalls     int
	updates      []*corev1.Secret
	getStarted   chan struct{}
	getStartOnce sync.Once
	blockGet     bool
}

func (*conflictRetryRepo) ListSecretsByLabel(context.Context, string, string) ([]corev1.Secret, error) {
	return nil, nil
}

func (r *conflictRetryRepo) GetSecret(ctx context.Context, _, _ string) (*corev1.Secret, error) {
	r.mu.Lock()
	r.getCalls++
	r.mu.Unlock()
	if r.getStarted != nil {
		r.getStartOnce.Do(func() { close(r.getStarted) })
	}
	if r.blockGet {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if r.getErr != nil {
		return nil, r.getErr
	}
	return r.latest.DeepCopy(), nil
}

func (r *conflictRetryRepo) UpdateSecret(_ context.Context, secret *corev1.Secret) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updates = append(r.updates, secret.DeepCopy())
	index := len(r.updates) - 1
	if index < len(r.updateErrs) {
		return r.updateErrs[index]
	}
	return nil
}

func (r *conflictRetryRepo) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.getCalls, len(r.updates)
}

func secretConflict(name string) error {
	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, name, errors.New("resource version conflict"))
	return fmt.Errorf("update secret team-a/%s: %w", name, conflict)
}

func managedSecret(path, resourceVersion string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "database",
			Namespace:       "team-a",
			ResourceVersion: resourceVersion,
			Labels:          map[string]string{domain.AnnotationInject: "true"},
			Annotations:     map[string]string{domain.AnnotationPath: path},
		},
		Data: map[string][]byte{"OLD": []byte("value")},
	}
}

func newConflictTestWorker(repo K8sSecretRepo, fetcher *syncMockFetcher) *SyncWorkerUseCase {
	w := NewSyncWorkerUseCase(map[string]domain.SecretFetcher{"vault": fetcher}, repo, "", time.Second)
	w.updateBackoff = wait.Backoff{Steps: 4}
	return w
}

type blockingListRepo struct {
	started chan struct{}
	result  chan error
}

func (r *blockingListRepo) ListSecretsByLabel(ctx context.Context, _, _ string) ([]corev1.Secret, error) {
	close(r.started)
	<-ctx.Done()
	r.result <- ctx.Err()
	return nil, ctx.Err()
}

func (*blockingListRepo) UpdateSecret(context.Context, *corev1.Secret) error {
	return nil
}

func (*blockingListRepo) GetSecret(context.Context, string, string) (*corev1.Secret, error) {
	return nil, errors.New("unexpected GetSecret call")
}

type blockingSyncFetcher struct {
	mu      sync.Mutex
	calls   int
	started chan struct{}
	result  chan error
	once    sync.Once
}

func (f *blockingSyncFetcher) FetchSecret(ctx context.Context, _ string, _ []string) (map[string]string, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	f.once.Do(func() { close(f.started) })
	<-ctx.Done()
	f.result <- ctx.Err()
	return nil, ctx.Err()
}

func (f *blockingSyncFetcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (m *mockK8sRepo) ListSecretsByLabel(_ context.Context, _, _ string) ([]corev1.Secret, error) {
	return m.secrets, m.listErr
}

func (m *mockK8sRepo) GetSecret(_ context.Context, namespace, name string) (*corev1.Secret, error) {
	m.getCalls++
	if m.getErr != nil {
		return nil, m.getErr
	}
	if m.latest != nil {
		return m.latest.DeepCopy(), nil
	}
	for i := range m.secrets {
		if m.secrets[i].Namespace == namespace && m.secrets[i].Name == name {
			return m.secrets[i].DeepCopy(), nil
		}
	}
	return nil, errors.New("secret not found in mock repository")
}

func (m *mockK8sRepo) UpdateSecret(_ context.Context, s *corev1.Secret) error {
	m.updated = append(m.updated, s.DeepCopy())
	return m.updateErr
}

func TestSyncSecret_RetriesConflictWithLatestSecret(t *testing.T) {
	initial := managedSecret("team-a/database", "1")
	latest := managedSecret("team-a/database", "2")
	latest.Labels["other-controller"] = "preserved"
	latest.Annotations["other-controller"] = "preserved"
	fetcher := &syncMockFetcher{data: map[string]string{"CURRENT": "new"}}
	repo := &conflictRetryRepo{latest: latest, updateErrs: []error{secretConflict(initial.Name)}}
	w := newConflictTestWorker(repo, fetcher)

	if err := w.syncSecret(context.Background(), initial); err != nil {
		t.Fatalf("syncSecret() error = %v", err)
	}
	getCalls, updateCalls := repo.counts()
	if getCalls != 1 || updateCalls != 2 {
		t.Fatalf("GET/update calls = %d/%d, want 1/2", getCalls, updateCalls)
	}
	if fetcher.calls != 1 {
		t.Fatalf("FetchSecret calls = %d, want 1", fetcher.calls)
	}
	got := repo.updates[1]
	if got.ResourceVersion != "2" || got.Labels["other-controller"] != "preserved" || got.Annotations["other-controller"] != "preserved" {
		t.Fatalf("retried metadata = resourceVersion %q, labels %v, annotations %v", got.ResourceVersion, got.Labels, got.Annotations)
	}
	if len(got.Data) != 1 || string(got.Data["CURRENT"]) != "new" {
		t.Fatalf("retried Data = %v, want complete remote snapshot", got.Data)
	}
}

func TestSyncSecret_SuccessDoesNotGetLatestSecret(t *testing.T) {
	secret := managedSecret("team-a/database", "1")
	fetcher := &syncMockFetcher{data: map[string]string{"CURRENT": "new"}}
	repo := &conflictRetryRepo{latest: secret}
	w := newConflictTestWorker(repo, fetcher)

	if err := w.syncSecret(context.Background(), secret); err != nil {
		t.Fatalf("syncSecret() error = %v", err)
	}
	getCalls, updateCalls := repo.counts()
	if getCalls != 0 || updateCalls != 1 {
		t.Fatalf("GET/update calls = %d/%d, want 0/1", getCalls, updateCalls)
	}
}

func TestSyncSecret_NonConflictUpdateErrorDoesNotRetry(t *testing.T) {
	secret := managedSecret("team-a/database", "1")
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, secret.Name, errors.New("forbidden"))
	fetcher := &syncMockFetcher{data: map[string]string{"CURRENT": "new"}}
	repo := &conflictRetryRepo{latest: secret, updateErrs: []error{forbidden}}
	w := newConflictTestWorker(repo, fetcher)

	err := w.syncSecret(context.Background(), secret)
	if !apierrors.IsForbidden(err) {
		t.Fatalf("syncSecret() error = %v, want forbidden", err)
	}
	getCalls, updateCalls := repo.counts()
	if getCalls != 0 || updateCalls != 1 {
		t.Fatalf("GET/update calls = %d/%d, want 0/1", getCalls, updateCalls)
	}
}

func TestSyncSecret_ConflictRetryExhausted(t *testing.T) {
	secret := managedSecret("team-a/database", "1")
	fetcher := &syncMockFetcher{data: map[string]string{"CURRENT": "new"}}
	repo := &conflictRetryRepo{latest: managedSecret("team-a/database", "2"), updateErrs: []error{
		secretConflict(secret.Name), secretConflict(secret.Name), secretConflict(secret.Name), secretConflict(secret.Name),
	}}
	w := newConflictTestWorker(repo, fetcher)

	err := w.syncSecret(context.Background(), secret)
	if !apierrors.IsConflict(err) {
		t.Fatalf("syncSecret() error = %v, want conflict", err)
	}
	getCalls, updateCalls := repo.counts()
	if getCalls != 3 || updateCalls != 4 {
		t.Fatalf("GET/update calls = %d/%d, want 3/4", getCalls, updateCalls)
	}
}

func TestSyncSecret_ReferenceChangedDuringConflictDoesNotUpdate(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*corev1.Secret)
		wantError string
	}{
		{name: "path changed", mutate: func(secret *corev1.Secret) {
			secret.Annotations[domain.AnnotationPath] = "team-a/other"
		}, wantError: "secret reference changed during update retry"},
		{name: "backend changed", mutate: func(secret *corev1.Secret) {
			secret.Annotations[domain.AnnotationBackend] = "aws"
		}, wantError: "secret reference changed during update retry"},
		{name: "keys changed", mutate: func(secret *corev1.Secret) {
			secret.Annotations[domain.AnnotationKeys] = `["CURRENT"]`
		}, wantError: "secret reference changed during update retry"},
		{name: "path removed", mutate: func(secret *corev1.Secret) {
			delete(secret.Annotations, domain.AnnotationPath)
		}, wantError: "secret reference changed during update retry"},
		{name: "keys malformed", mutate: func(secret *corev1.Secret) {
			secret.Annotations[domain.AnnotationKeys] = `not-json`
		}, wantError: "parse secret reference during update retry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := managedSecret("team-a/database", "1")
			latest := managedSecret("team-a/database", "2")
			tt.mutate(latest)
			fetcher := &syncMockFetcher{data: map[string]string{"CURRENT": "new"}}
			repo := &conflictRetryRepo{latest: latest, updateErrs: []error{secretConflict(secret.Name)}}
			w := newConflictTestWorker(repo, fetcher)

			err := w.syncSecret(context.Background(), secret)
			if err == nil || apierrors.IsConflict(err) || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("syncSecret() error = %v, want %q", err, tt.wantError)
			}
			getCalls, updateCalls := repo.counts()
			if getCalls != 1 || updateCalls != 1 || fetcher.calls != 1 {
				t.Fatalf("GET/update/fetch calls = %d/%d/%d, want 1/1/1", getCalls, updateCalls, fetcher.calls)
			}
		})
	}
}

func TestSyncSecret_OptInRemovedDuringConflictDoesNotUpdate(t *testing.T) {
	secret := managedSecret("team-a/database", "1")
	latest := managedSecret("team-a/database", "2")
	delete(latest.Labels, domain.AnnotationInject)
	fetcher := &syncMockFetcher{data: map[string]string{"CURRENT": "new"}}
	repo := &conflictRetryRepo{latest: latest, updateErrs: []error{secretConflict(secret.Name)}}
	w := newConflictTestWorker(repo, fetcher)

	err := w.syncSecret(context.Background(), secret)
	if err == nil || !strings.Contains(err.Error(), "secret is no longer opted in for synchronization") {
		t.Fatalf("syncSecret() error = %v, want opt-in removed error", err)
	}
	getCalls, updateCalls := repo.counts()
	if getCalls != 1 || updateCalls != 1 {
		t.Fatalf("GET/update calls = %d/%d, want 1/1", getCalls, updateCalls)
	}
}

func TestSyncSecret_ConflictRetryStopsOnContextCancellation(t *testing.T) {
	secret := managedSecret("team-a/database", "1")
	fetcher := &syncMockFetcher{data: map[string]string{"CURRENT": "new"}}
	repo := &conflictRetryRepo{
		latest:     managedSecret("team-a/database", "2"),
		updateErrs: []error{secretConflict(secret.Name)},
		getStarted: make(chan struct{}),
		blockGet:   true,
	}
	w := newConflictTestWorker(repo, fetcher)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.syncSecret(ctx, secret) }()

	select {
	case <-repo.getStarted:
	case err := <-done:
		t.Fatalf("syncSecret() returned before retry GET: %v", err)
	case <-time.After(time.Second):
		t.Fatal("retry GET did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("syncSecret() error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("syncSecret() did not stop after cancellation")
	}
	getCalls, updateCalls := repo.counts()
	if getCalls != 1 || updateCalls != 1 {
		t.Fatalf("GET/update calls = %d/%d, want 1/1", getCalls, updateCalls)
	}
}

// newSyncWorker 建立一個用於測試的 SyncWorkerUseCase（interval=1s, nop logger）。
func newSyncWorker(repo K8sSecretRepo, fetchers map[string]domain.SecretFetcher) *SyncWorkerUseCase {
	return NewSyncWorkerUseCase(fetchers, repo, "", time.Second)
}

// ---- syncOnce tests ----

func TestSyncOnce_UpdatesWhenValueDiffers(t *testing.T) {
	t.Parallel()
	repo := &mockK8sRepo{
		secrets: []corev1.Secret{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "myapp",
					Namespace: "default",
					Annotations: map[string]string{
						domain.AnnotationInject:  "true",
						domain.AnnotationPath:    "myapp/config",
						domain.AnnotationBackend: "vault",
					},
				},
				Data: map[string][]byte{"DB_PASS": []byte("old")},
			},
		},
	}
	w := newSyncWorker(repo, map[string]domain.SecretFetcher{
		"vault": &syncMockFetcher{data: map[string]string{"DB_PASS": "new"}},
	})

	w.syncOnce(context.Background())

	if len(repo.updated) != 1 {
		t.Fatalf("expected 1 UpdateSecret call, got %d", len(repo.updated))
	}
	if got := string(repo.updated[0].Data["DB_PASS"]); got != "new" {
		t.Errorf("DB_PASS = %q, want %q", got, "new")
	}
}

func TestSyncOnce_ReplacesDataAndRevokesMissingKeys(t *testing.T) {
	t.Parallel()
	fetcher := &syncMockFetcher{data: map[string]string{"ACTIVE": "current"}}
	repo := &mockK8sRepo{secrets: []corev1.Secret{{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
			domain.AnnotationPath: "myapp/config",
		}},
		Data: map[string][]byte{
			"ACTIVE":  []byte("newer-local"),
			"REVOKED": []byte("old"),
		},
	}}}
	w := newSyncWorker(repo, map[string]domain.SecretFetcher{"vault": fetcher})

	w.syncOnce(context.Background())

	if fetcher.calls != 1 {
		t.Fatalf("fetch calls = %d, want 1", fetcher.calls)
	}
	if len(repo.updated) != 1 {
		t.Fatalf("UpdateSecret calls = %d, want 1", len(repo.updated))
	}
	got := repo.updated[0].Data
	if len(got) != 1 || string(got["ACTIVE"]) != "current" {
		t.Fatalf("updated snapshot = %v, want only ACTIVE=current", got)
	}
	if _, exists := got["REVOKED"]; exists {
		t.Fatal("remotely revoked REVOKED key must not be retained")
	}
}

func TestSyncOnce_EmptyRemoteDataClearsSecret(t *testing.T) {
	t.Parallel()
	fetcher := &syncMockFetcher{data: map[string]string{}}
	repo := &mockK8sRepo{secrets: []corev1.Secret{{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
			domain.AnnotationPath: "myapp/config",
		}},
		Data: map[string][]byte{"REVOKED": []byte("old")},
	}}}
	w := newSyncWorker(repo, map[string]domain.SecretFetcher{"vault": fetcher})

	w.syncOnce(context.Background())

	if fetcher.calls != 1 {
		t.Fatalf("fetch calls = %d, want 1", fetcher.calls)
	}
	if len(repo.updated) != 1 {
		t.Fatalf("UpdateSecret calls = %d, want 1", len(repo.updated))
	}
	if len(repo.updated[0].Data) != 0 {
		t.Fatalf("successful empty snapshot must clear Secret.Data, got %v", repo.updated[0].Data)
	}
}

func TestSyncOnce_EmptySnapshotsSkipUpdate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		current map[string][]byte
		remote  map[string]string
	}{
		{name: "nil current and nil remote", current: nil, remote: nil},
		{name: "empty current and nil remote", current: map[string][]byte{}, remote: nil},
		{name: "nil current and empty remote", current: nil, remote: map[string]string{}},
		{name: "empty current and empty remote", current: map[string][]byte{}, remote: map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fetcher := &syncMockFetcher{data: tt.remote}
			repo := &mockK8sRepo{secrets: []corev1.Secret{{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
					domain.AnnotationPath: "myapp/config",
				}},
				Data: tt.current,
			}}}
			w := newSyncWorker(repo, map[string]domain.SecretFetcher{"vault": fetcher})

			w.syncOnce(context.Background())

			if fetcher.calls != 1 {
				t.Fatalf("fetch calls = %d, want 1", fetcher.calls)
			}
			if len(repo.updated) != 0 {
				t.Fatalf("UpdateSecret calls for equal empty snapshot = %d, want 0", len(repo.updated))
			}
		})
	}
}

func TestSyncOnce_FetchFailurePreservesData(t *testing.T) {
	t.Parallel()
	fetcher := &syncMockFetcher{err: errors.New("backend temporarily unavailable")}
	repo := &mockK8sRepo{secrets: []corev1.Secret{{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
			domain.AnnotationPath: "myapp/config",
		}},
		Data: map[string][]byte{"KEEP": []byte("current")},
	}}}
	original := repo.secrets[0].DeepCopy()
	w := newSyncWorker(repo, map[string]domain.SecretFetcher{"vault": fetcher})

	w.syncOnce(context.Background())

	if fetcher.calls != 1 {
		t.Fatalf("fetch calls = %d, want 1", fetcher.calls)
	}
	if len(repo.updated) != 0 {
		t.Fatalf("UpdateSecret calls after fetch failure = %d, want 0", len(repo.updated))
	}
	if !maps.EqualFunc(repo.secrets[0].Data, original.Data, bytes.Equal) {
		t.Fatalf("fetch failure must not change original data, got %v", repo.secrets[0].Data)
	}
}

func TestSyncOnce_RequestedKeysReplaceWholeDataSnapshot(t *testing.T) {
	t.Parallel()
	fetcher := &syncMockFetcher{data: map[string]string{"ACTIVE": "current"}}
	repo := &mockK8sRepo{secrets: []corev1.Secret{{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
			domain.AnnotationPath: "myapp/config",
			domain.AnnotationKeys: `["ACTIVE"]`,
		}},
		Data: map[string][]byte{
			"ACTIVE": []byte("old"),
			"MANUAL": []byte("keep-me"),
		},
	}}}
	w := newSyncWorker(repo, map[string]domain.SecretFetcher{"vault": fetcher})

	w.syncOnce(context.Background())

	if fetcher.calls != 1 {
		t.Fatalf("fetch calls = %d, want 1", fetcher.calls)
	}
	if len(repo.updated) != 1 {
		t.Fatalf("UpdateSecret calls = %d, want 1", len(repo.updated))
	}
	got := repo.updated[0].Data
	if len(got) != 1 || string(got["ACTIVE"]) != "current" {
		t.Fatalf("updated snapshot with selected keys = %v, want only ACTIVE=current", got)
	}
	if _, exists := got["MANUAL"]; exists {
		t.Fatal("managed Secret must not retain manual keys outside the remote snapshot")
	}
}

func TestSyncOnce_SkipsWhenValuesIdentical(t *testing.T) {
	t.Parallel()
	repo := &mockK8sRepo{
		secrets: []corev1.Secret{
			{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						domain.AnnotationInject: "true",
						domain.AnnotationPath:   "myapp/config",
					},
				},
				Data: map[string][]byte{"DB_PASS": []byte("same")},
			},
		},
	}
	w := newSyncWorker(repo, map[string]domain.SecretFetcher{
		"vault": &syncMockFetcher{data: map[string]string{"DB_PASS": "same"}},
	})

	w.syncOnce(context.Background())

	if len(repo.updated) != 0 {
		t.Errorf("expected 0 UpdateSecret calls, got %d", len(repo.updated))
	}
}

func TestSyncOnce_SkipsSecretWithoutPath(t *testing.T) {
	t.Parallel()
	repo := &mockK8sRepo{
		secrets: []corev1.Secret{
			{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						domain.AnnotationInject: "true",
						// path 未設定 → ParseSecretRef 回傳 nil
					},
				},
			},
		},
	}
	w := newSyncWorker(repo, map[string]domain.SecretFetcher{
		"vault": &syncMockFetcher{data: map[string]string{"KEY": "val"}},
	})

	w.syncOnce(context.Background()) // 不應 panic 或 update

	if len(repo.updated) != 0 {
		t.Errorf("expected 0 updates, got %d", len(repo.updated))
	}
}

func TestSyncOnce_UnknownBackendIsSkipped(t *testing.T) {
	t.Parallel()
	repo := &mockK8sRepo{
		secrets: []corev1.Secret{
			{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						domain.AnnotationInject:  "true",
						domain.AnnotationPath:    "myapp/config",
						domain.AnnotationBackend: "nonexistent",
					},
				},
			},
		},
	}
	w := newSyncWorker(repo, map[string]domain.SecretFetcher{
		"vault": &syncMockFetcher{data: map[string]string{"KEY": "val"}},
	})

	w.syncOnce(context.Background())

	if len(repo.updated) != 0 {
		t.Errorf("expected 0 updates for unknown backend, got %d", len(repo.updated))
	}
}

// ---- Run 優雅關機測試 ----

func TestRun_StopsOnContextCancellation(t *testing.T) {
	t.Parallel()
	repo := &mockK8sRepo{}
	w := NewSyncWorkerUseCase(
		map[string]domain.SecretFetcher{"vault": &syncMockFetcher{}},
		repo,
		"",
		100*time.Millisecond, // 短間隔讓測試快速執行
	)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	cancel()

	select {
	case <-done:
		// 正常退出
	case <-time.After(2 * time.Second):
		t.Error("Run() did not stop within 2s after context cancellation")
	}
}

func TestRun_CancelsInFlightListAndWaitsForExit(t *testing.T) {
	repo := &blockingListRepo{started: make(chan struct{}), result: make(chan error, 1)}
	w := NewSyncWorkerUseCase(nil, repo, "", 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()

	select {
	case <-repo.started:
	case <-time.After(time.Second):
		t.Fatal("ListSecretsByLabel did not start")
	}
	cancel()

	select {
	case err := <-repo.result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ListSecretsByLabel context error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("ListSecretsByLabel did not receive cancellation")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not exit after in-flight list cancellation")
	}
}

func TestRun_CancelsInFlightFetchAndWaitsForExit(t *testing.T) {
	const backend = "shutdown-cancellation-test"
	fetcher := &blockingSyncFetcher{started: make(chan struct{}), result: make(chan error, 1)}
	repo := &mockK8sRepo{secrets: []corev1.Secret{{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
		domain.AnnotationPath:    "myapp/config",
		domain.AnnotationBackend: backend,
	}}}}}
	errorCounter := metrics.SyncErrorsTotal.WithLabelValues(backend)
	errorsBefore := counterValue(t, errorCounter)
	w := NewSyncWorkerUseCase(map[string]domain.SecretFetcher{backend: fetcher}, repo, "", 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()

	select {
	case <-fetcher.started:
	case <-time.After(time.Second):
		t.Fatal("FetchSecret did not start")
	}
	cancel()

	select {
	case err := <-fetcher.result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("FetchSecret context error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("FetchSecret did not receive cancellation")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not exit after in-flight fetch cancellation")
	}
	if errorsAfter := counterValue(t, errorCounter); errorsAfter != errorsBefore {
		t.Fatalf("sync errors after shutdown cancellation = %v, want %v", errorsAfter, errorsBefore)
	}
}

func TestSyncOnce_CancellationStopsRemainingSecrets(t *testing.T) {
	fetcher := &blockingSyncFetcher{started: make(chan struct{}), result: make(chan error, 2)}
	repo := &mockK8sRepo{secrets: []corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{domain.AnnotationPath: "first"}}},
		{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{domain.AnnotationPath: "second"}}},
	}}
	w := newSyncWorker(repo, map[string]domain.SecretFetcher{"vault": fetcher})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.syncOnce(ctx)
	}()

	select {
	case <-fetcher.started:
	case <-time.After(time.Second):
		t.Fatal("first FetchSecret did not start")
	}
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("syncOnce did not exit after cancellation")
	}
	if got := fetcher.callCount(); got != 1 {
		t.Fatalf("FetchSecret calls after cancellation = %d, want 1", got)
	}
	if len(repo.updated) != 0 {
		t.Fatalf("UpdateSecret calls after cancellation = %d, want 0", len(repo.updated))
	}
}

func TestRun_SyncRoundStillHasIntervalDeadline(t *testing.T) {
	fetcher := &blockingSyncFetcher{started: make(chan struct{}), result: make(chan error, 1)}
	repo := &mockK8sRepo{secrets: []corev1.Secret{{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
		domain.AnnotationPath: "myapp/config",
	}}}}}
	w := NewSyncWorkerUseCase(map[string]domain.SecretFetcher{"vault": fetcher}, repo, "", 30*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()

	select {
	case <-fetcher.started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("FetchSecret did not start")
	}
	select {
	case err := <-fetcher.result:
		if !errors.Is(err, context.DeadlineExceeded) {
			cancel()
			t.Fatalf("FetchSecret context error = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(time.Second):
		cancel()
		t.Fatal("FetchSecret did not receive interval deadline")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not exit after cancellation")
	}
}
