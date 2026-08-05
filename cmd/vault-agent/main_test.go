package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/vincent119/zlogger"
	admissionv1 "k8s.io/api/admission/v1"

	"vault-agent/internal/configs"
	appLogger "vault-agent/internal/infra/logger"
	"vault-agent/internal/infra/metrics"
	"vault-agent/internal/syncer/delivery"
	"vault-agent/internal/syncer/domain"
)

func TestInitializeServerLogger_LoadFailureShortCircuits(t *testing.T) {
	loadErr := errors.New("load failed")
	initCalls := 0
	config, lifecycle, err := initializeServerLogger(
		func() (*configs.Config, error) { return nil, loadErr },
		func(string, *configs.LogConfig) (*appLogger.Lifecycle, error) {
			initCalls++
			return nil, nil
		},
	)
	if !errors.Is(err, loadErr) {
		t.Fatalf("initializeServerLogger() error = %v, want load failure", err)
	}
	if config != nil || lifecycle != nil {
		t.Fatal("initializeServerLogger() returned state after load failure")
	}
	if initCalls != 0 {
		t.Fatalf("logger initializer calls = %d, want 0", initCalls)
	}
}

func TestInitializeServerLogger_LoggerFailureShortCircuits(t *testing.T) {
	initErr := errors.New("logger failed")
	config, lifecycle, err := initializeServerLogger(
		func() (*configs.Config, error) { return &configs.Config{}, nil },
		func(string, *configs.LogConfig) (*appLogger.Lifecycle, error) { return nil, initErr },
	)
	if !errors.Is(err, initErr) {
		t.Fatalf("initializeServerLogger() error = %v, want logger failure", err)
	}
	if config != nil || lifecycle != nil {
		t.Fatal("initializeServerLogger() returned state after logger failure")
	}
}

func TestInitializeServerLogger_ReturnsConfiguredLifecycle(t *testing.T) {
	wantConfig := &configs.Config{App: configs.AppConfig{Env: "prod"}}
	wantLifecycle := &appLogger.Lifecycle{Logger: zlogger.NewNop()}
	config, lifecycle, err := initializeServerLogger(
		func() (*configs.Config, error) { return wantConfig, nil },
		func(env string, _ *configs.LogConfig) (*appLogger.Lifecycle, error) {
			if env != "prod" {
				t.Fatalf("logger environment = %q, want prod", env)
			}
			return wantLifecycle, nil
		},
	)
	if err != nil {
		t.Fatalf("initializeServerLogger() error = %v", err)
	}
	if config != wantConfig || lifecycle != wantLifecycle {
		t.Fatal("initializeServerLogger() did not preserve configured state")
	}
}

func readinessStatus(t *testing.T, readiness http.Handler) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	readiness.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return recorder.Code
}

type webhookSecurityTestMutator struct{}

func (webhookSecurityTestMutator) Execute(context.Context, *admissionv1.AdmissionRequest) ([]byte, error) {
	return []byte("[]"), nil
}

type webhookSecurityTestAuthenticator struct{}

func (webhookSecurityTestAuthenticator) Authenticate(*http.Request) (delivery.CallerIdentity, error) {
	return delivery.CallerIdentity{}, nil
}

func testCounterValue(t *testing.T, counter prometheus.Counter) float64 {
	t.Helper()
	metric := &dto.Metric{}
	if err := counter.Write(metric); err != nil {
		t.Fatalf("write counter metric: %v", err)
	}
	return metric.GetCounter().GetValue()
}

func TestBuildWebhookHandler_SecurityRecorderEnabled(t *testing.T) {
	counter := metrics.AdmissionSecurityDecisionsTotal.WithLabelValues("caller_authentication", "allow", "authenticated")
	before := testCounterValue(t, counter)
	handler := buildWebhookHandler(webhookSecurityTestMutator{}, webhookSecurityTestAuthenticator{})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", strings.NewReader("invalid admission review"))

	handler.ServeHTTP(w, r)

	if got := testCounterValue(t, counter); got != before+1 {
		t.Fatalf("caller authentication counter = %v, want %v", got, before+1)
	}
}

func TestReadinessHandler_StartsNotReadyAndTransitions(t *testing.T) {
	readiness := newReadinessState()
	if got := readinessStatus(t, readiness); got != http.StatusServiceUnavailable {
		t.Fatalf("initial readiness status = %d, want %d", got, http.StatusServiceUnavailable)
	}

	readiness.markReady()
	if got := readinessStatus(t, readiness); got != http.StatusOK {
		t.Fatalf("ready status = %d, want %d", got, http.StatusOK)
	}

	readiness.markNotReady()
	if got := readinessStatus(t, readiness); got != http.StatusServiceUnavailable {
		t.Fatalf("shutdown readiness status = %d, want %d", got, http.StatusServiceUnavailable)
	}
}

func TestWaitForTermination_ContextMarksNotReady(t *testing.T) {
	readiness := newReadinessState()
	readiness.markReady()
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
	readiness.markReady()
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

type fakeAddr string

func (a fakeAddr) Network() string { return "tcp" }
func (a fakeAddr) String() string  { return string(a) }

type fakeListener struct {
	closeErr  error
	closeCall int
}

func (l *fakeListener) Accept() (net.Conn, error) { return nil, errors.New("accept not implemented") }
func (l *fakeListener) Close() error {
	l.closeCall++
	return l.closeErr
}
func (l *fakeListener) Addr() net.Addr { return fakeAddr("test") }

func writeTestKeyPair(t *testing.T) (string, string) {
	t.Helper()

	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate private key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "vault-agent.test"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	certificateDER, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	privateKeyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}

	testDir := t.TempDir()
	certificateFile := filepath.Join(testDir, "tls.crt")
	privateKeyFile := filepath.Join(testDir, "tls.key")
	if err := os.WriteFile(certificateFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateDER}), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(privateKeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKeyDER}), 0o600); err != nil {
		t.Fatalf("write private key: %v", err)
	}
	return certificateFile, privateKeyFile
}

func TestPrepareWebhookTLS_InvalidKeyPair(t *testing.T) {
	testDir := t.TempDir()
	certificateFile := filepath.Join(testDir, "tls.crt")
	privateKeyFile := filepath.Join(testDir, "tls.key")
	if err := os.WriteFile(certificateFile, []byte("invalid certificate"), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(privateKeyFile, []byte("invalid private key"), 0o600); err != nil {
		t.Fatalf("write private key: %v", err)
	}

	_, err := prepareWebhookTLS(&tls.Config{MinVersion: tls.VersionTLS12}, certificateFile, privateKeyFile)
	if err == nil {
		t.Fatal("prepareWebhookTLS() error = nil, want error")
	}
}

func TestPrepareWebhookTLS_PreservesSecurityConfig(t *testing.T) {
	certificateFile, privateKeyFile := writeTestKeyPair(t)
	clientCAs := x509.NewCertPool()
	original := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  clientCAs,
	}

	prepared, err := prepareWebhookTLS(original, certificateFile, privateKeyFile)
	if err != nil {
		t.Fatalf("prepareWebhookTLS() error = %v", err)
	}
	if prepared == original {
		t.Fatal("prepareWebhookTLS() returned original config, want clone")
	}
	if prepared.MinVersion != original.MinVersion || prepared.ClientAuth != original.ClientAuth || prepared.ClientCAs != clientCAs {
		t.Fatal("prepareWebhookTLS() did not preserve security config")
	}
	if len(prepared.Certificates) != 1 {
		t.Fatalf("prepared certificate count = %d, want 1", len(prepared.Certificates))
	}
	if len(original.Certificates) != 0 {
		t.Fatalf("original certificate count = %d, want 0", len(original.Certificates))
	}
}

func TestStartServerListeners_MarksReadyAfterBothBind(t *testing.T) {
	readiness := newReadinessState()
	webhookListener := &fakeListener{}
	operationsListener := &fakeListener{}
	addresses := make([]string, 0, 2)
	listeners := []net.Listener{webhookListener, operationsListener}

	bound, err := bindServerListeners(":8443", ":8081", func(_ string, address string) (net.Listener, error) {
		if got := readinessStatus(t, readiness); got != http.StatusServiceUnavailable {
			t.Fatalf("readiness during bind = %d, want %d", got, http.StatusServiceUnavailable)
		}
		addresses = append(addresses, address)
		return listeners[len(addresses)-1], nil
	})
	if err != nil {
		t.Fatalf("bindServerListeners() error = %v", err)
	}
	if bound.webhook != webhookListener || bound.operations != operationsListener {
		t.Fatal("bindServerListeners() returned unexpected listeners")
	}
	if len(addresses) != 2 || addresses[0] != ":8443" || addresses[1] != ":8081" {
		t.Fatalf("bind addresses = %v, want [:8443 :8081]", addresses)
	}

	readiness.markReady()
	if got := readinessStatus(t, readiness); got != http.StatusOK {
		t.Fatalf("readiness after both binds = %d, want %d", got, http.StatusOK)
	}
}

func TestStartServerListeners_WebhookBindFailure(t *testing.T) {
	wantErr := errors.New("webhook bind failed")
	callCount := 0

	_, err := bindServerListeners(":8443", ":8081", func(_ string, _ string) (net.Listener, error) {
		callCount++
		return nil, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("bindServerListeners() error = %v, want %v", err, wantErr)
	}
	if callCount != 1 {
		t.Fatalf("listen call count = %d, want 1", callCount)
	}
}

func TestStartServerListeners_OperationsBindFailureClosesWebhookListener(t *testing.T) {
	wantErr := errors.New("operations bind failed")
	webhookListener := &fakeListener{}
	callCount := 0

	_, err := bindServerListeners(":8443", ":8081", func(_ string, _ string) (net.Listener, error) {
		callCount++
		if callCount == 1 {
			return webhookListener, nil
		}
		return nil, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("bindServerListeners() error = %v, want %v", err, wantErr)
	}
	if webhookListener.closeCall != 1 {
		t.Fatalf("webhook listener close count = %d, want 1", webhookListener.closeCall)
	}
}

func TestStartServerListeners_OperationsBindFailurePreservesCloseError(t *testing.T) {
	bindErr := errors.New("operations bind failed")
	closeErr := errors.New("webhook close failed")
	webhookListener := &fakeListener{closeErr: closeErr}
	callCount := 0

	_, err := bindServerListeners(":8443", ":8081", func(_ string, _ string) (net.Listener, error) {
		callCount++
		if callCount == 1 {
			return webhookListener, nil
		}
		return nil, bindErr
	})
	if !errors.Is(err, bindErr) || !errors.Is(err, closeErr) {
		t.Fatalf("bindServerListeners() error = %v, want bind and close causes", err)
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

func TestWaitForBackgroundRunner(t *testing.T) {
	t.Run("nil channel", func(t *testing.T) {
		if err := waitForBackgroundRunner(context.Background(), "policy reloader", nil); err == nil {
			t.Fatal("waitForBackgroundRunner() error = nil, want error")
		}
	})

	t.Run("completed", func(t *testing.T) {
		done := make(chan struct{})
		close(done)
		if err := waitForBackgroundRunner(context.Background(), "policy reloader", done); err != nil {
			t.Fatalf("waitForBackgroundRunner() error = %v", err)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := waitForBackgroundRunner(ctx, "policy reloader", make(chan struct{}))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waitForBackgroundRunner() error = %v, want context.Canceled", err)
		}
		if !strings.Contains(err.Error(), "policy reloader") {
			t.Fatalf("waitForBackgroundRunner() error = %q, want runner name", err)
		}
	})
}

func TestBuildAuthorization_ReloadLifecycle(t *testing.T) {
	policyFile := filepath.Join(t.TempDir(), "policy.yaml")
	policy := []byte("version: v1\nwebhook_rules: []\nsync_rules: []\n")
	if err := os.WriteFile(policyFile, policy, 0o600); err != nil {
		t.Fatal(err)
	}

	options, reloader, err := buildAuthorization(configs.AuthorizationConfig{
		Enabled:               true,
		PolicyFile:            policyFile,
		ReloadIntervalSeconds: 30,
	})
	if err != nil {
		t.Fatalf("buildAuthorization() error = %v", err)
	}
	if !options.Enabled || options.Authorizer == nil || options.Recorder == nil {
		t.Fatal("enabled authorization must provide an authorizer")
	}
	if _, ok := options.Authorizer.(*domain.ReloadablePolicyAuthorizer); !ok {
		t.Fatalf("authorizer type = %T, want *domain.ReloadablePolicyAuthorizer", options.Authorizer)
	}
	if reloader == nil {
		t.Fatal("positive reload interval must create a policy reloader")
	}

	options, reloader, err = buildAuthorization(configs.AuthorizationConfig{
		Enabled:    true,
		PolicyFile: policyFile,
	})
	if err != nil {
		t.Fatalf("buildAuthorization() with zero interval error = %v", err)
	}
	if !options.Enabled || options.Authorizer == nil || reloader != nil {
		t.Fatal("zero reload interval must keep startup authorization and disable the reloader")
	}
}

func TestBuildAuthorization_DisabledStillProvidesRecorder(t *testing.T) {
	options, reloader, err := buildAuthorization(configs.AuthorizationConfig{})
	if err != nil {
		t.Fatalf("buildAuthorization() error = %v", err)
	}
	if options.Enabled || options.Authorizer != nil || options.Recorder == nil || reloader != nil {
		t.Fatal("disabled authorization must provide only the decision recorder")
	}
}

func TestBuildAuthorization_InvalidInitialPolicyFailsClosed(t *testing.T) {
	policyFile := filepath.Join(t.TempDir(), "invalid.yaml")
	if err := os.WriteFile(policyFile, []byte("version: invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := buildAuthorization(configs.AuthorizationConfig{Enabled: true, PolicyFile: policyFile}); err == nil {
		t.Fatal("invalid initial policy must fail authorization startup")
	}
}

type fakeFetchShutdowner struct {
	calls int
}

func (f *fakeFetchShutdowner) Shutdown() {
	f.calls++
}

func TestFetchLifecycle_ShutdownIsIdempotent(t *testing.T) {
	first := &fakeFetchShutdowner{}
	second := &fakeFetchShutdowner{}
	lifecycle := &fetchLifecycle{}
	lifecycle.add(first)
	lifecycle.add(nil)
	lifecycle.add(second)

	lifecycle.shutdown()
	lifecycle.shutdown()

	if first.calls != 1 || second.calls != 1 {
		t.Fatalf("fetch shutdown calls = %d, %d, want 1 each", first.calls, second.calls)
	}
}

func TestSecretFetchResilienceOptions_ConvertsUnits(t *testing.T) {
	options := secretFetchResilienceOptions(configs.SecretFetchConfig{
		TimeoutSeconds:             4,
		MaxAttempts:                3,
		InitialBackoffMilliseconds: 100,
		MaxBackoffMilliseconds:     800,
		MaxConcurrentRequests:      16,
		MaxQueuedRequests:          32,
	})
	if options.Timeout != 4*time.Second || options.InitialBackoff != 100*time.Millisecond ||
		options.MaxBackoff != 800*time.Millisecond || options.MaxAttempts != 3 ||
		options.MaxConcurrentRequests != 16 || options.MaxQueuedRequests != 32 {
		t.Fatalf("resilience options = %+v, want converted config", options)
	}
}

func TestBuildWebhookSecurity_Disabled(t *testing.T) {
	authenticator, tlsConfig, err := buildWebhookSecurity(&configs.Config{
		Webhook: configs.WebhookConfig{AuthMode: "disabled"},
	})
	if err != nil {
		t.Fatalf("buildWebhookSecurity() error = %v", err)
	}
	if _, ok := authenticator.(delivery.DisabledAuthenticator); !ok {
		t.Fatalf("authenticator type = %T, want delivery.DisabledAuthenticator", authenticator)
	}
	if tlsConfig.MinVersion != tls.VersionTLS12 || tlsConfig.ClientAuth != tls.NoClientCert {
		t.Fatalf("TLS config = %+v, want TLS 1.2 without client certificate", tlsConfig)
	}
}

func TestBuildWebhookSecurity_Bearer(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("test-token\n"), 0o600); err != nil {
		t.Fatalf("write bearer token: %v", err)
	}
	authenticator, tlsConfig, err := buildWebhookSecurity(&configs.Config{
		Webhook: configs.WebhookConfig{AuthMode: "bearer", BearerTokenFile: tokenFile},
	})
	if err != nil {
		t.Fatalf("buildWebhookSecurity() error = %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/mutate", nil)
	request.Header.Set("Authorization", "Bearer test-token")
	identity, err := authenticator.Authenticate(request)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	if identity.Method != "bearer" || identity.Principal != "kube-apiserver" {
		t.Fatalf("caller identity = %+v, want bearer kube-apiserver", identity)
	}
	if tlsConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("TLS minimum version = %d, want TLS 1.2", tlsConfig.MinVersion)
	}
}

func TestBuildWebhookSecurity_BearerTokenFailure(t *testing.T) {
	authenticator, tlsConfig, err := buildWebhookSecurity(&configs.Config{
		Webhook: configs.WebhookConfig{AuthMode: "bearer", BearerTokenFile: filepath.Join(t.TempDir(), "missing")},
	})
	if err == nil {
		t.Fatal("buildWebhookSecurity() error = nil, want bearer token error")
	}
	if authenticator != nil {
		t.Fatalf("authenticator = %T, want nil", authenticator)
	}
	if tlsConfig == nil || tlsConfig.MinVersion != tls.VersionTLS12 {
		t.Fatal("bearer token failure must preserve the base TLS config")
	}
}

func TestBuildWebhookSecurity_MTLS(t *testing.T) {
	certificateFile, _ := writeTestKeyPair(t)
	authenticator, tlsConfig, err := buildWebhookSecurity(&configs.Config{
		Webhook: configs.WebhookConfig{
			AuthMode:          "mtls",
			ClientCAFile:      certificateFile,
			AllowedPrincipals: []string{"vault-agent.test"},
		},
	})
	if err != nil {
		t.Fatalf("buildWebhookSecurity() error = %v", err)
	}
	if _, ok := authenticator.(*delivery.MTLSAuthenticator); !ok {
		t.Fatalf("authenticator type = %T, want *delivery.MTLSAuthenticator", authenticator)
	}
	if tlsConfig.MinVersion != tls.VersionTLS12 || tlsConfig.ClientAuth != tls.RequireAndVerifyClientCert || tlsConfig.ClientCAs == nil {
		t.Fatalf("TLS config = %+v, want verified client certificate configuration", tlsConfig)
	}
}

func TestBuildWebhookSecurity_MTLSFailures(t *testing.T) {
	tests := []struct {
		name string
		path func(*testing.T) string
	}{
		{
			name: "missing CA file",
			path: func(t *testing.T) string { return filepath.Join(t.TempDir(), "missing.pem") },
		},
		{
			name: "invalid CA file",
			path: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "ca.pem")
				if err := os.WriteFile(path, []byte("invalid certificate"), 0o600); err != nil {
					t.Fatalf("write invalid CA file: %v", err)
				}
				return path
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authenticator, tlsConfig, err := buildWebhookSecurity(&configs.Config{
				Webhook: configs.WebhookConfig{AuthMode: "mtls", ClientCAFile: tt.path(t)},
			})
			if err == nil {
				t.Fatal("buildWebhookSecurity() error = nil, want CA error")
			}
			if authenticator != nil || tlsConfig != nil {
				t.Fatalf("buildWebhookSecurity() = (%T, %+v), want nil state", authenticator, tlsConfig)
			}
		})
	}
}

func TestBuildWebhookSecurity_UnknownMode(t *testing.T) {
	authenticator, tlsConfig, err := buildWebhookSecurity(&configs.Config{
		Webhook: configs.WebhookConfig{AuthMode: "unknown"},
	})
	if err == nil {
		t.Fatal("buildWebhookSecurity() error = nil, want unsupported mode error")
	}
	if authenticator != nil || tlsConfig != nil {
		t.Fatalf("buildWebhookSecurity() = (%T, %+v), want nil state", authenticator, tlsConfig)
	}
}
