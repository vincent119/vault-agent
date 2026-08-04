package application

import (
	"context"
	"errors"
	"time"

	"github.com/vincent119/zlogger"

	"vault-agent/internal/infra/metrics"
	"vault-agent/internal/syncer/domain"
)

type policyTicker interface {
	Chan() <-chan time.Time
	Stop()
}

type realPolicyTicker struct {
	*time.Ticker
}

func (t realPolicyTicker) Chan() <-chan time.Time { return t.C }

// PolicyReloader 定期建立完整候選 snapshot，驗證成功後才原子發布。
type PolicyReloader struct {
	policyFile   string
	policyDir    string
	interval     time.Duration
	authorizer   *domain.ReloadablePolicyAuthorizer
	loadSnapshot func(string, string) (*domain.PolicySnapshot, error)
	newTicker    func(time.Duration) policyTicker
	now          func() time.Time
}

// NewPolicyReloader 建立 policy polling runner。
func NewPolicyReloader(
	policyFile string,
	policyDir string,
	interval time.Duration,
	authorizer *domain.ReloadablePolicyAuthorizer,
) *PolicyReloader {
	return &PolicyReloader{
		policyFile:   policyFile,
		policyDir:    policyDir,
		interval:     interval,
		authorizer:   authorizer,
		loadSnapshot: domain.LoadPolicySnapshot,
		newTicker: func(interval time.Duration) policyTicker {
			return realPolicyTicker{Ticker: time.NewTicker(interval)}
		},
		now: time.Now,
	}
}

// Run 啟動定期重載，並在 context 取消時停止。
func (r *PolicyReloader) Run(ctx context.Context) {
	if r == nil || r.interval <= 0 || r.authorizer == nil {
		return
	}
	ctx = zlogger.WithComponent(ctx, "policy_reloader")
	ticker := r.newTicker(r.interval)
	defer ticker.Stop()

	zlogger.InfoContext(ctx, "workload policy reloader started", zlogger.Duration("interval", r.interval))
	for {
		select {
		case <-ctx.Done():
			zlogger.InfoContext(ctx, "workload policy reloader stopped")
			return
		case <-ticker.Chan():
			r.reloadOnce(ctx)
		}
	}
}

func (r *PolicyReloader) reloadOnce(ctx context.Context) {
	snapshot, err := r.loadSnapshot(r.policyFile, r.policyDir)
	if err != nil {
		metrics.PolicyReloadTotal.WithLabelValues("failure").Inc()
		if errors.Is(err, domain.ErrPolicySourceChanged) {
			zlogger.DebugContext(ctx, "workload policy source changed during reload; retrying later")
			return
		}
		// Policy error 可能包含敏感 metadata，因此只記錄固定摘要。
		zlogger.WarnContext(ctx, "workload policy reload failed; keeping last known good policy")
		return
	}

	generation, changed := r.authorizer.Publish(snapshot)
	if !changed {
		metrics.PolicyReloadTotal.WithLabelValues("unchanged").Inc()
		return
	}
	metrics.PolicyGeneration.Set(float64(generation))
	metrics.PolicyReloadTotal.WithLabelValues("success").Inc()
	metrics.PolicyLastReloadSuccessUnixTime.Set(float64(r.now().Unix()))
	zlogger.InfoContext(ctx, "workload policy reloaded", zlogger.Int("generation", int(generation)))
}
