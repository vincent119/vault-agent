// Package main 提供 Vault Agent 的進入點，使用 github.com/vincent119/commons/graceful 做優雅啟動與關機。
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"vault-agent/internal/configs"
	"vault-agent/internal/infra/logger"
	"vault-agent/internal/infra/metrics"
	"vault-agent/internal/infra/telemetry"
	"vault-agent/internal/syncer/application"
	"vault-agent/internal/syncer/delivery"
	"vault-agent/internal/syncer/domain"
	"vault-agent/internal/syncer/infra"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/vincent119/commons/graceful"
	"github.com/vincent119/zlogger"
)

type syncWorkerRunner interface {
	Run(context.Context)
}

type backgroundRunner interface {
	Run(context.Context)
}

type readinessState struct {
	ready atomic.Bool
}

type fetchShutdowner interface {
	Shutdown()
}

type fetchLifecycle struct {
	once     sync.Once
	fetchers []fetchShutdowner
}

type loadConfigFunc func() (*configs.Config, error)
type initLoggerFunc func(string, *configs.LogConfig) (*logger.Lifecycle, error)

func initializeServerLogger(loadConfig loadConfigFunc, initLogger initLoggerFunc) (*configs.Config, *logger.Lifecycle, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("load config: %w", err)
	}
	lifecycle, err := initLogger(cfg.App.Env, &cfg.Log)
	if err != nil {
		return nil, nil, fmt.Errorf("initialize logger: %w", err)
	}
	return cfg, lifecycle, nil
}

func (l *fetchLifecycle) add(fetcher fetchShutdowner) {
	if fetcher != nil {
		l.fetchers = append(l.fetchers, fetcher)
	}
}

func (l *fetchLifecycle) shutdown() {
	l.once.Do(func() {
		for _, fetcher := range l.fetchers {
			fetcher.Shutdown()
		}
	})
}

func secretFetchResilienceOptions(config configs.SecretFetchConfig) infra.ResilienceOptions {
	return infra.ResilienceOptions{
		Timeout:               time.Duration(config.TimeoutSeconds) * time.Second,
		MaxAttempts:           config.MaxAttempts,
		InitialBackoff:        time.Duration(config.InitialBackoffMilliseconds) * time.Millisecond,
		MaxBackoff:            time.Duration(config.MaxBackoffMilliseconds) * time.Millisecond,
		MaxConcurrentRequests: config.MaxConcurrentRequests,
		MaxQueuedRequests:     config.MaxQueuedRequests,
	}
}

func newReadinessState() *readinessState {
	return &readinessState{}
}

func (s *readinessState) markReady() {
	s.ready.Store(true)
}

func (s *readinessState) markNotReady() {
	s.ready.Store(false)
}

func (s *readinessState) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	if !s.ready.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

type listenFunc func(network, address string) (net.Listener, error)

type serverListeners struct {
	webhook    net.Listener
	operations net.Listener
}

func prepareWebhookTLS(config *tls.Config, certificateFile, privateKeyFile string) (*tls.Config, error) {
	if config == nil {
		return nil, fmt.Errorf("webhook TLS config is nil")
	}
	certificate, err := tls.LoadX509KeyPair(certificateFile, privateKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load webhook TLS key pair: %w", err)
	}
	prepared := config.Clone()
	prepared.Certificates = []tls.Certificate{certificate}
	return prepared, nil
}

func bindServerListeners(webhookAddress, operationsAddress string, listen listenFunc) (*serverListeners, error) {
	webhookListener, err := listen("tcp", webhookAddress)
	if err != nil {
		return nil, fmt.Errorf("bind webhook listener: %w", err)
	}
	operationsListener, err := listen("tcp", operationsAddress)
	if err != nil {
		bindErr := fmt.Errorf("bind operations listener: %w", err)
		if closeErr := webhookListener.Close(); closeErr != nil {
			return nil, errors.Join(bindErr, fmt.Errorf("close webhook listener: %w", closeErr))
		}
		return nil, bindErr
	}
	return &serverListeners{webhook: webhookListener, operations: operationsListener}, nil
}

func waitForTermination(ctx context.Context, serverErrors <-chan error, readiness *readinessState) error {
	select {
	case err := <-serverErrors:
		readiness.markNotReady()
		return err
	case <-ctx.Done():
		readiness.markNotReady()
		return nil
	}
}

func startSyncWorker(parent context.Context, worker syncWorkerRunner) (context.CancelFunc, <-chan struct{}) {
	return startBackgroundRunner(parent, worker)
}

func startBackgroundRunner(parent context.Context, runner backgroundRunner) (context.CancelFunc, <-chan struct{}) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.Run(ctx)
	}()
	return cancel, done
}

func waitForSyncWorker(ctx context.Context, done <-chan struct{}) error {
	if done == nil {
		return fmt.Errorf("sync worker done channel is nil")
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for sync worker: %w", ctx.Err())
	}
}

func waitForBackgroundRunner(ctx context.Context, name string, done <-chan struct{}) error {
	if done == nil {
		return fmt.Errorf("%s done channel is nil", name)
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for %s: %w", name, ctx.Err())
	}
}

func buildAuthorization(config configs.AuthorizationConfig) (application.AuthorizationOptions, *application.PolicyReloader, error) {
	recorder := application.NewAuthorizationDecisionRecorder(application.AuthorizationAuditOptions{
		Enabled:         config.Audit.Enabled,
		IncludeIdentity: config.Audit.IncludeIdentity,
	})
	options := application.AuthorizationOptions{Recorder: recorder}
	if !config.Enabled {
		return options, nil, nil
	}
	snapshot, err := domain.LoadPolicySnapshot(config.PolicyFile, config.PolicyDir)
	if err != nil {
		return application.AuthorizationOptions{}, nil, err
	}
	authorizer := domain.NewReloadablePolicyAuthorizer(snapshot)
	options.Enabled = true
	options.Authorizer = authorizer
	if config.ReloadIntervalSeconds == 0 {
		return options, nil, nil
	}
	reloader := application.NewPolicyReloader(
		config.PolicyFile,
		config.PolicyDir,
		time.Duration(config.ReloadIntervalSeconds)*time.Second,
		authorizer,
	)
	return options, reloader, nil
}

func main() {
	if len(os.Args) > 1 {
		os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
	}
	if err := runServer(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func runServer() error {
	// 1. 載入設定並初始化全域 Logger
	cfg, loggerLifecycle, err := initializeServerLogger(configs.LoadConfig, logger.InitLogger)
	if err != nil {
		return err
	}
	log := loggerLifecycle.Logger
	defer func() { _ = loggerLifecycle.Close() }()

	log.Info("config loaded",
		zlogger.String("app.name", cfg.App.Name),
		zlogger.String("app.name", cfg.App.Name),
		zlogger.String("app.env", cfg.App.Env),
		zlogger.Int("app.port", cfg.App.Port),
		zlogger.Bool("telemetry.enabled", cfg.Telemetry.Enabled),
		zlogger.Bool("metrics.enabled", cfg.Metrics.Enabled),
		zlogger.Bool("metrics.basic_auth.enabled", cfg.Metrics.BasicAuth != ""),
		zlogger.Bool("k8s.kubeconfig.provided", cfg.K8s.Kubeconfig != ""),
		zlogger.String("k8s.namespace", cfg.K8s.Namespace),
		zlogger.Int("sync.interval_seconds", cfg.Sync.IntervalSeconds),
		zlogger.String("vault.mount_path", cfg.Vault.MountPath),
		zlogger.Bool("vault.token.provided", cfg.Vault.Token != ""),
		zlogger.Bool("vault.k8s_auth.provided", cfg.Vault.AuthK8sPath != "" && cfg.Vault.AuthK8sRole != ""),
		zlogger.String("aws.region", cfg.AWS.Region),
		zlogger.Int("secret_fetch.timeout_seconds", cfg.SecretFetch.TimeoutSeconds),
		zlogger.Int("secret_fetch.max_attempts", cfg.SecretFetch.MaxAttempts),
		zlogger.Int("secret_fetch.max_concurrent_requests", cfg.SecretFetch.MaxConcurrentRequests),
		zlogger.Int("secret_fetch.max_queued_requests", cfg.SecretFetch.MaxQueuedRequests),
	)

	// 2. OTLP Tracing（僅在 telemetry.enabled 時）
	var shutdownTracer func(context.Context) error
	if cfg.Telemetry.Enabled {
		if cfg.Telemetry.OTLPEndpoint == "" {
			log.Info("telemetry enabled (stdout exporter)")
		} else {
			log.Info("telemetry enabled (otlp exporter)",
				zlogger.String("telemetry.otlp_endpoint", cfg.Telemetry.OTLPEndpoint),
				zlogger.String("telemetry.otlp_transport", cfg.Telemetry.OTLPTransport),
				zlogger.String("telemetry.otlp_compression", cfg.Telemetry.OTLPCompression),
				zlogger.Bool("telemetry.otlp_headers.set", cfg.Telemetry.OTLPHeaders != ""),
				zlogger.Bool("telemetry.otlp_basic_auth.set", cfg.Telemetry.OTLPBasicAuth != ""))
		}
		st, err := telemetry.InitTracer(context.Background(), cfg.App.Name, &cfg.Telemetry)
		if err != nil {
			log.Warn("init tracer failed, continuing without tracing", zlogger.Err(err))
		} else {
			shutdownTracer = st
		}
	} else {
		log.Info("telemetry disabled")
	}

	// 3. K8s Repository（kubeconfig 為空時僅用 In-Cluster）
	k8sRepo, err := infra.NewK8sRepository(cfg.K8s.Kubeconfig)
	if err != nil {
		log.Warn("k8s repository disabled (no kubeconfig and not in-cluster), sync worker will not run", zlogger.Err(err))
		k8sRepo = nil
	} else {
		log.Info("k8s repository initialized")
	}

	// 4. 機密來源 Fetchers
	fetchers := make(map[string]domain.SecretFetcher)
	fetchLifecycle := &fetchLifecycle{}
	resilienceOptions := secretFetchResilienceOptions(cfg.SecretFetch)
	if cfg.Vault.Token != "" {
		log.Info("vault backend enabled (token auth)")
		vaultClient, err := infra.NewVaultClient(cfg.Vault.Address, cfg.Vault.Token, cfg.Vault.MountPath)
		if err != nil {
			log.Fatal("init vault client failed", zlogger.Err(err))
		}
		resilient, err := infra.NewResilientSecretFetcher("vault", vaultClient, resilienceOptions)
		if err != nil {
			log.Fatal("init vault resilience failed", zlogger.Err(err))
		}
		fetchLifecycle.add(resilient)
		fetchers["vault"] = resilient
	} else if cfg.Vault.AuthK8sPath != "" && cfg.Vault.AuthK8sRole != "" {
		log.Info("vault backend enabled (kubernetes auth)")
		vaultClient, err := infra.NewVaultClientWithK8sAuth(context.Background(), cfg.Vault.Address, cfg.Vault.MountPath, cfg.Vault.AuthK8sPath, cfg.Vault.AuthK8sRole)
		if err != nil {
			log.Fatal("init vault client failed", zlogger.Err(err))
		}
		resilient, err := infra.NewResilientSecretFetcher("vault", vaultClient, resilienceOptions)
		if err != nil {
			log.Fatal("init vault resilience failed", zlogger.Err(err))
		}
		fetchLifecycle.add(resilient)
		fetchers["vault"] = resilient
	} else {
		log.Warn("vault not configured (no token nor k8s auth), backend vault will be unavailable for mutate/sync")
	}

	log.Info("aws backend enabled", zlogger.String("aws.region", cfg.AWS.Region))
	awsClient, err := infra.NewAWSClient(context.Background(), cfg.AWS.Region)
	if err != nil {
		log.Fatal("init aws client failed", zlogger.Err(err))
	}
	resilientAWS, err := infra.NewResilientSecretFetcher("aws", awsClient, resilienceOptions)
	if err != nil {
		log.Fatal("init aws resilience failed", zlogger.Err(err))
	}
	fetchLifecycle.add(resilientAWS)
	fetchers["aws"] = resilientAWS

	// 5. Application 層
	metrics.InitMetrics()
	authzOptions, policyReloader, err := buildAuthorization(cfg.Authorization)
	if err != nil {
		log.Fatal("failed to load workload policy", zlogger.Err(err))
	}
	if cfg.Authorization.Enabled {
		metrics.AuthorizationEnforcementEnabled.Set(1)
		metrics.RecordInitialPolicyGeneration()
	} else {
		log.Warn("workload authorization is disabled; external backend policy is the only path authorization boundary")
		metrics.AuthorizationEnforcementEnabled.Set(0)
		metrics.PolicyGeneration.Set(0)
		metrics.PolicyLastReloadSuccessUnixTime.Set(0)
	}
	mutateUC := application.NewMutateUseCase(fetchers, authzOptions)
	var syncWorker *application.SyncWorkerUseCase
	if k8sRepo != nil {
		log.Info("sync worker enabled")
		syncWorker = application.NewSyncWorkerUseCase(
			fetchers,
			k8sRepo,
			cfg.K8s.Namespace,
			time.Duration(cfg.Sync.IntervalSeconds)*time.Second,
			authzOptions,
		)
	} else {
		log.Info("sync worker disabled")
	}

	// 6. 分離 Webhook 與維運路由
	readiness := newReadinessState()
	authenticator, webhookTLS, err := buildWebhookSecurity(cfg)
	if err != nil {
		log.Fatal("failed to configure webhook security", zlogger.Err(err))
	}
	webhookMux := http.NewServeMux()
	webhookMux.Handle("/mutate", buildWebhookHandler(mutateUC, authenticator))
	operationsMux := http.NewServeMux()
	if cfg.Metrics.Enabled {
		if cfg.Metrics.BasicAuth != "" {
			log.Info("metrics enabled (basic auth)")
		} else {
			log.Info("metrics enabled")
		}
		operationsMux.Handle("/metrics", metrics.WrapWithBasicAuth(promhttp.Handler(), cfg.Metrics.BasicAuth))
	} else {
		log.Info("metrics disabled")
	}
	operationsMux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	operationsMux.Handle("/readyz", readiness)

	webhookServer := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Webhook.Port),
		Handler:           webhookMux,
		TLSConfig:         webhookTLS,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	operationsServer := &http.Server{Addr: fmt.Sprintf(":%d", cfg.Operations.Port), Handler: operationsMux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}

	// 7. 組裝 graceful 主任務：啟動 Sync Worker（若有）+ HTTP Server，等候訊號
	tlsCfg := cfg.TLS
	var syncWorkerDone <-chan struct{}
	var policyReloaderDone <-chan struct{}
	task := func(ctx context.Context) error {
		if syncWorker != nil {
			cancelWorker, done := startSyncWorker(ctx, syncWorker)
			defer cancelWorker()
			syncWorkerDone = done
		}
		if policyReloader != nil {
			cancelReloader, done := startBackgroundRunner(ctx, policyReloader)
			defer cancelReloader()
			policyReloaderDone = done
		}

		preparedTLS, err := prepareWebhookTLS(webhookServer.TLSConfig, tlsCfg.CertFile, tlsCfg.KeyFile)
		if err != nil {
			return err
		}
		listeners, err := bindServerListeners(webhookServer.Addr, operationsServer.Addr, net.Listen)
		if err != nil {
			return err
		}
		webhookServer.TLSConfig = preparedTLS
		errCh := make(chan error, 2)
		serve := func(run func() error) {
			serveErr := run()
			if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				errCh <- serveErr
			}
		}
		go serve(func() error { return webhookServer.ServeTLS(listeners.webhook, "", "") })
		go serve(func() error { return operationsServer.Serve(listeners.operations) })
		readiness.markReady()
		log.Info("servers listening", zlogger.String("webhook.addr", webhookServer.Addr), zlogger.String("operations.addr", operationsServer.Addr))
		waitErr := waitForTermination(ctx, errCh, readiness)
		if ctx.Err() != nil {
			log.Info("shutdown signal received")
		}
		return waitErr
	}

	opts := []graceful.Option{
		graceful.WithTimeout(30 * time.Second),
	}
	// graceful 以 LIFO 執行 cleaners；依此註冊才能先停止 HTTP、再等待背景任務、最後關閉 tracer。
	if shutdownTracer != nil {
		opts = append(opts, graceful.WithCleanup(func(ctx context.Context) error {
			log.Info("shutting down tracer...")
			return shutdownTracer(ctx)
		}))
	}
	if syncWorker != nil {
		opts = append(opts, graceful.WithCleanup(func(ctx context.Context) error {
			log.Info("waiting for sync worker to stop")
			return waitForSyncWorker(ctx, syncWorkerDone)
		}))
	}
	if policyReloader != nil {
		opts = append(opts, graceful.WithCleanup(func(ctx context.Context) error {
			log.Info("waiting for policy reloader to stop")
			return waitForBackgroundRunner(ctx, "policy reloader", policyReloaderDone)
		}))
	}
	opts = append(opts, graceful.WithCleanup(func(ctx context.Context) error {
		log.Info("shutting down HTTP servers")
		if err := webhookServer.Shutdown(ctx); err != nil {
			_ = webhookServer.Close()
			return err
		}
		return operationsServer.Shutdown(ctx)
	}))
	opts = append(opts, graceful.WithCleanup(func(context.Context) error {
		log.Info("canceling external secret fetch operations")
		fetchLifecycle.shutdown()
		return nil
	}))

	if err := graceful.Run(task, opts...); err != nil {
		log.Error("application exited with error", zlogger.Err(err))
		// graceful 已執行完 cleanup，這裡只負責 exit code
	}
	log.Info("server exited")
	return nil
}

func buildWebhookHandler(mutator delivery.Mutator, authenticator delivery.RequestAuthenticator) *delivery.WebhookHandler {
	return delivery.NewWebhookHandler(mutator, authenticator, delivery.NewAdmissionSecurityRecorder())
}

func buildWebhookSecurity(cfg *configs.Config) (delivery.RequestAuthenticator, *tls.Config, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	switch cfg.Webhook.AuthMode {
	case "disabled":
		return delivery.DisabledAuthenticator{}, tlsConfig, nil
	case "bearer":
		authenticator, err := delivery.NewBearerAuthenticator(cfg.Webhook.BearerTokenFile)
		if err != nil {
			return nil, tlsConfig, err
		}
		return authenticator, tlsConfig, nil
	case "mtls":
		pem, err := os.ReadFile(cfg.Webhook.ClientCAFile)
		if err != nil {
			return nil, nil, fmt.Errorf("read webhook client CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, nil, fmt.Errorf("webhook client CA contains no valid certificates")
		}
		tlsConfig.ClientCAs = pool
		tlsConfig.ClientAuth = tls.RequireAndVerifyClientCert
		return delivery.NewMTLSAuthenticator(cfg.Webhook.AllowedPrincipals), tlsConfig, nil
	default:
		return nil, nil, fmt.Errorf("unknown webhook authentication mode")
	}
}
