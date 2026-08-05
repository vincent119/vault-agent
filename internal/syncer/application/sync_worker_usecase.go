package application

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/vincent119/zlogger"
	corev1 "k8s.io/api/core/v1"

	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/wait"
	k8sretry "k8s.io/client-go/util/retry"

	"vault-agent/internal/infra/metrics"
	"vault-agent/internal/syncer/domain"
)

// K8sSecretRepo 定義 Sync Worker 需要的 K8s 操作介面（Interface Segregation）。
type K8sSecretRepo interface {
	ListSecretsByLabel(ctx context.Context, namespace, labelSelector string) ([]corev1.Secret, error)
	GetSecret(ctx context.Context, namespace, name string) (*corev1.Secret, error)
	UpdateSecret(ctx context.Context, secret *corev1.Secret) error
}

// SyncWorkerUseCase 定時掃描帶有同步標籤的 K8s Secret，並從機密來源重整更新。
type SyncWorkerUseCase struct {
	fetchers      map[string]domain.SecretFetcher
	k8s           K8sSecretRepo
	namespace     string
	syncInterval  time.Duration
	labelSelector string
	authorization AuthorizationOptions
	updateBackoff wait.Backoff
}

// NewSyncWorkerUseCase 建立 SyncWorkerUseCase。
func NewSyncWorkerUseCase(
	fetchers map[string]domain.SecretFetcher,
	k8s K8sSecretRepo,
	namespace string,
	syncInterval time.Duration,
	options ...AuthorizationOptions,
) *SyncWorkerUseCase {
	uc := &SyncWorkerUseCase{
		fetchers:      fetchers,
		k8s:           k8s,
		namespace:     namespace,
		syncInterval:  syncInterval,
		labelSelector: domain.AnnotationInject + "=true",
		updateBackoff: k8sretry.DefaultBackoff,
	}
	if len(options) > 0 {
		uc.authorization = options[0]
	}
	return uc
}

// Run 啟動定時輪詢。監聽 ctx.Done() 以支援優雅關機。
// 每輪 syncOnce 同時繼承父層取消與 syncInterval deadline，
// 避免關機後仍持續存取外部機密或處理剩餘 Secret。
func (uc *SyncWorkerUseCase) Run(ctx context.Context) {
	ctx = zlogger.WithComponent(ctx, "sync_worker")
	ticker := time.NewTicker(uc.syncInterval)
	defer ticker.Stop()

	zlogger.InfoContext(ctx, "sync worker started", zlogger.Duration("interval", uc.syncInterval))

	for {
		select {
		case <-ctx.Done():
			zlogger.InfoContext(ctx, "sync worker stopped")
			return
		case <-ticker.C:
			func() {
				syncCtx, cancel := context.WithTimeout(ctx, uc.syncInterval)
				defer cancel()
				syncCtx = zlogger.WithComponent(syncCtx, "sync_worker")
				syncCtx = zlogger.WithOperation(syncCtx, "sync_once")
				uc.syncOnce(syncCtx)
			}()
		}
	}
}

// syncOnce 執行一次完整的掃描與同步循環。
func (uc *SyncWorkerUseCase) syncOnce(ctx context.Context) {
	zlogger.DebugContext(ctx, "starting secret scan", zlogger.String("namespace", uc.namespace))
	secrets, err := uc.k8s.ListSecretsByLabel(ctx, uc.namespace, uc.labelSelector)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		zlogger.ErrorContext(ctx, "list secrets failed", zlogger.String("error.category", "operation_failed"))
		return
	}

	zlogger.DebugContext(ctx, "scan completed", zlogger.Int("secrets_count", len(secrets)))
	for i := range secrets {
		if ctx.Err() != nil {
			return
		}
		s := &secrets[i]
		if err := uc.syncSecret(ctx, s); err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return
			}
			zlogger.ErrorContext(ctx, "sync secret failed", zlogger.String("error.category", SafeErrorCategory(err)))
			if ctx.Err() != nil {
				return
			}
		}
	}
}

// syncSecret 針對單一 Secret，從對應的機密來源重新拉取資料並比對後更新。
func (uc *SyncWorkerUseCase) syncSecret(ctx context.Context, secret *corev1.Secret) error {
	zlogger.DebugContext(ctx, "evaluating secret", zlogger.String("namespace", secret.Namespace), zlogger.String("name", secret.Name))
	ref, err := domain.ParseSecretRef(secret.Annotations)
	if err != nil {
		return ErrInvalidSecretReference
	}
	if ref == nil {
		return nil
	}
	observation := AuthorizationObservation{
		Surface:   AuthorizationSurfaceSync,
		Backend:   ref.Backend,
		Namespace: secret.Namespace,
	}
	if uc.authorization.Enabled {
		if uc.authorization.Authorizer == nil {
			observation.Decision = AuthorizationDecisionDeny
			observation.Reason = AuthorizationReasonNotInitialized
			recordAuthorization(ctx, uc.authorization, observation)
			return ErrAuthorizationNotInitialized
		}
		decision := uc.authorization.Authorizer.AuthorizeSync(secret.Namespace, *ref)
		if !decision.Allowed {
			observation.Decision = AuthorizationDecisionDeny
			observation.Reason = AuthorizationReasonNoMatchingRule
			recordAuthorization(ctx, uc.authorization, observation)
			return ErrAuthorizationDenied
		}
		observation.Decision = AuthorizationDecisionAllow
		observation.Reason = AuthorizationReasonMatched
	} else {
		observation.Decision = AuthorizationDecisionBypass
		observation.Reason = AuthorizationReasonDisabled
	}
	recordAuthorization(ctx, uc.authorization, observation)

	fetcher, ok := uc.fetchers[ref.Backend]
	if !ok {
		zlogger.WarnContext(ctx, "unknown backend, skipping secret",
			zlogger.String("backend", normalizeAuthorizationBackend(ref.Backend)),
		)
		return nil
	}

	timer := prometheus.NewTimer(metrics.SecretFetchDuration.WithLabelValues(ref.Backend))
	data, fetchErr := fetcher.FetchSecret(ctx, ref.Path, ref.Keys)
	timer.ObserveDuration()
	if fetchErr != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			metrics.SyncErrorsTotal.WithLabelValues(ref.Backend).Inc()
		}
		if errors.Is(fetchErr, context.Canceled) || errors.Is(fetchErr, context.DeadlineExceeded) {
			return fetchErr
		}
		if errors.Is(fetchErr, domain.ErrSecretNotFound) {
			return domain.ErrSecretNotFound
		}
		return domain.ErrSecretFetchFailed
	}

	// 遠端成功回傳的資料是受管 Secret.Data 的完整快照，
	// 因此必須整體取代，才能將遠端已撤銷的 key 從 Kubernetes 移除。
	desiredData := buildSecretData(data)
	if secretDataEqual(secret.Data, desiredData) {
		zlogger.DebugContext(ctx, "secret data unchanged, skipping update", zlogger.String("namespace", secret.Namespace), zlogger.String("name", secret.Name))
		return nil
	}
	zlogger.InfoContext(ctx, "updating secret",
		zlogger.String("namespace", secret.Namespace),
		zlogger.String("name", secret.Name),
	)
	return uc.updateSecretWithRetry(ctx, secret, *ref, desiredData)
}

func (uc *SyncWorkerUseCase) updateSecretWithRetry(
	ctx context.Context,
	listed *corev1.Secret,
	ref domain.SecretRef,
	desiredData map[string][]byte,
) error {
	attempt := 0
	var lastConflict error
	err := wait.ExponentialBackoffWithContext(ctx, uc.updateBackoff, func(ctx context.Context) (bool, error) {
		candidate := listed.DeepCopy()
		if attempt > 0 {
			latest, err := uc.k8s.GetSecret(ctx, listed.Namespace, listed.Name)
			if err != nil {
				return false, err
			}
			if latest == nil {
				return false, fmt.Errorf("get secret returned nil during update retry: %s/%s", listed.Namespace, listed.Name)
			}
			if latest.Labels[domain.AnnotationInject] != "true" {
				return false, fmt.Errorf("secret is no longer opted in for synchronization: %s/%s", listed.Namespace, listed.Name)
			}
			latestRef, err := domain.ParseSecretRef(latest.Annotations)
			if err != nil {
				return false, fmt.Errorf("parse secret reference during update retry for %s/%s: %w", listed.Namespace, listed.Name, err)
			}
			if latestRef == nil || !secretRefsEqual(ref, *latestRef) {
				return false, fmt.Errorf("secret reference changed during update retry: %s/%s", listed.Namespace, listed.Name)
			}
			if secretDataEqual(latest.Data, desiredData) {
				return true, nil
			}
			candidate = latest.DeepCopy()
		}

		candidate.Data = cloneSecretData(desiredData)
		attempt++
		if err := uc.k8s.UpdateSecret(ctx, candidate); err != nil {
			if !apierrors.IsConflict(err) {
				return false, err
			}
			lastConflict = err
			zlogger.DebugContext(ctx, "secret update conflict",
				zlogger.String("namespace", listed.Namespace),
				zlogger.String("name", listed.Name),
				zlogger.Int("attempt", attempt),
			)
			return false, nil
		}
		return true, nil
	})
	if wait.Interrupted(err) &&
		!errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded) &&
		lastConflict != nil {
		return fmt.Errorf("secret update conflict retries exhausted: %w", lastConflict)
	}
	return err
}

func buildSecretData(data map[string]string) map[string][]byte {
	desired := make(map[string][]byte, len(data))
	for key, value := range data {
		desired[key] = []byte(value)
	}
	return desired
}

func cloneSecretData(data map[string][]byte) map[string][]byte {
	cloned := make(map[string][]byte, len(data))
	for key, value := range data {
		cloned[key] = bytes.Clone(value)
	}
	return cloned
}

func secretRefsEqual(left, right domain.SecretRef) bool {
	return left.Backend == right.Backend && left.Path == right.Path && slices.Equal(left.Keys, right.Keys)
}

func secretDataEqual(current, desired map[string][]byte) bool {
	if len(current) != len(desired) {
		return false
	}
	for key, desiredValue := range desired {
		currentValue, ok := current[key]
		if !ok || !bytes.Equal(currentValue, desiredValue) {
			return false
		}
	}
	return true
}
