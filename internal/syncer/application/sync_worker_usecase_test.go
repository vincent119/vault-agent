package application

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"vault-agent/internal/infra/metrics"
	"vault-agent/internal/syncer/domain"
)

// syncMockFetcher 是 domain.SecretFetcher 的測試替身（避免與 mutate test 的 mockFetcher 衝突）。
type syncMockFetcher struct {
	data  map[string]string
	err   error
	calls int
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
	return s.data, s.err
}

func TestSyncWorker_UnauthorizedReferenceDoesNotFetchOrUpdate(t *testing.T) {
	fetcher := &syncMockFetcher{data: map[string]string{"KEY": "value"}}
	repo := &mockK8sRepo{secrets: []corev1.Secret{{ObjectMeta: metav1.ObjectMeta{
		Name: "secret", Namespace: "team-a", Annotations: map[string]string{
			domain.AnnotationPath: "teams/team-b/db", domain.AnnotationBackend: "vault",
		},
	}}}}
	policy := &domain.Policy{Version: "v1", SyncRules: []domain.PolicyRule{{
		ID: "team-a", Namespaces: []string{"team-a"}, Resources: []domain.ResourceRule{{Backend: "vault", PathPrefixes: []string{"teams/team-a/"}}},
	}}}
	w := NewSyncWorkerUseCase(map[string]domain.SecretFetcher{"vault": fetcher}, repo, "", time.Second,
		AuthorizationOptions{Enabled: true, Authorizer: domain.NewPolicyAuthorizer(policy)})
	w.syncOnce(context.Background())
	if fetcher.calls != 0 || len(repo.updated) != 0 {
		t.Fatalf("未授權同步不得 fetch/update，fetch=%d update=%d", fetcher.calls, len(repo.updated))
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

	t.Run("跨 namespace path 拒絕且無副作用", func(t *testing.T) {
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
			t.Fatalf("跨 namespace 拒絕後 fetch 次數 = %d，預期 0", fetcher.calls)
		}
		if len(repo.updated) != 0 {
			t.Fatalf("跨 namespace 拒絕後 UpdateSecret 次數 = %d，預期 0", len(repo.updated))
		}
		if !maps.EqualFunc(repo.secrets[0].Data, original.Data, bytes.Equal) {
			t.Fatalf("跨 namespace 拒絕後原 Data 不得改變，實際 = %v", repo.secrets[0].Data)
		}
	})

	t.Run("同 namespace path 允許並可同步", func(t *testing.T) {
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
			t.Fatalf("同 namespace 允許後 fetch 次數 = %d，預期 1", fetcher.calls)
		}
		if len(repo.updated) != 1 || string(repo.updated[0].Data["KEY"]) != "new" {
			t.Fatalf("同 namespace 應成功同步，updates = %d", len(repo.updated))
		}
	})
}

// mockK8sRepo 是 K8sSecretRepo 的測試替身，記錄所有 UpdateSecret 呼叫。
type mockK8sRepo struct {
	secrets   []corev1.Secret
	listErr   error
	updated   []*corev1.Secret
	updateErr error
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

func (m *mockK8sRepo) UpdateSecret(_ context.Context, s *corev1.Secret) error {
	m.updated = append(m.updated, s.DeepCopy())
	return m.updateErr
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
		t.Fatalf("fetch 次數 = %d，預期 1", fetcher.calls)
	}
	if len(repo.updated) != 1 {
		t.Fatalf("UpdateSecret 次數 = %d，預期 1", len(repo.updated))
	}
	got := repo.updated[0].Data
	if len(got) != 1 || string(got["ACTIVE"]) != "current" {
		t.Fatalf("更新快照 = %v，預期只含 ACTIVE=current", got)
	}
	if _, exists := got["REVOKED"]; exists {
		t.Fatal("遠端已撤銷的 REVOKED key 不得保留")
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
		t.Fatalf("fetch 次數 = %d，預期 1", fetcher.calls)
	}
	if len(repo.updated) != 1 {
		t.Fatalf("UpdateSecret 次數 = %d，預期 1", len(repo.updated))
	}
	if len(repo.updated[0].Data) != 0 {
		t.Fatalf("成功空快照應清空 Secret.Data，實際 = %v", repo.updated[0].Data)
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
				t.Fatalf("fetch 次數 = %d，預期 1", fetcher.calls)
			}
			if len(repo.updated) != 0 {
				t.Fatalf("空快照相等時 UpdateSecret 次數 = %d，預期 0", len(repo.updated))
			}
		})
	}
}

func TestSyncOnce_FetchFailurePreservesData(t *testing.T) {
	t.Parallel()
	fetcher := &syncMockFetcher{err: errors.New("後端暫時不可用")}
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
		t.Fatalf("fetch 次數 = %d，預期 1", fetcher.calls)
	}
	if len(repo.updated) != 0 {
		t.Fatalf("fetch 失敗時 UpdateSecret 次數 = %d，預期 0", len(repo.updated))
	}
	if !maps.EqualFunc(repo.secrets[0].Data, original.Data, bytes.Equal) {
		t.Fatalf("fetch 失敗不得改變原 Data，實際 = %v", repo.secrets[0].Data)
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
		t.Fatalf("fetch 次數 = %d，預期 1", fetcher.calls)
	}
	if len(repo.updated) != 1 {
		t.Fatalf("UpdateSecret 次數 = %d，預期 1", len(repo.updated))
	}
	got := repo.updated[0].Data
	if len(got) != 1 || string(got["ACTIVE"]) != "current" {
		t.Fatalf("指定 keys 後的更新快照 = %v，預期只含 ACTIVE=current", got)
	}
	if _, exists := got["MANUAL"]; exists {
		t.Fatal("受管 Secret 不得保留遠端快照外的手動 key")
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
