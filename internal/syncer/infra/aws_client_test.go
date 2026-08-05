package infra

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"vault-agent/internal/syncer/domain"
)

type fakeSecretsManager struct {
	output *secretsmanager.GetSecretValueOutput
	err    error
}

type fakeRetryClassifier bool

func (f fakeRetryClassifier) IsErrorRetryable(error) bool { return bool(f) }

func TestAWSClient_ClassifiesBackendErrors(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		retryable bool
		want      error
	}{
		{name: "not found", err: &types.ResourceNotFoundException{}, retryable: true, want: domain.ErrSecretNotFound},
		{name: "retryable", err: errors.New("transient"), retryable: true, want: domain.ErrSecretFetchRetryable},
		{name: "permanent", err: errors.New("permanent"), retryable: false, want: domain.ErrSecretFetchFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &AWSClient{sm: fakeSecretsManager{err: tt.err}, retryClassifier: fakeRetryClassifier(tt.retryable)}
			_, err := client.FetchSecret(t.Context(), "team/app", nil)
			if !errors.Is(err, tt.want) {
				t.Fatalf("FetchSecret() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestLoadAWSConfig_DisablesNestedRetries(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	cfg, err := loadAWSConfig(t.Context(), "ap-northeast-1")
	if err != nil {
		t.Fatalf("loadAWSConfig() error = %v", err)
	}
	if attempts := cfg.RetryMaxAttempts; attempts != 1 {
		t.Fatalf("AWS retry max attempts = %d, want 1", attempts)
	}
}

func (f fakeSecretsManager) GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	return f.output, f.err
}

func TestAWSClient_FetchSecretRedactsBackendError(t *testing.T) {
	marker := "arn:aws:secretsmanager:region:account:secret:customer-production"
	client := &AWSClient{sm: fakeSecretsManager{err: errors.New(marker)}}
	_, err := client.FetchSecret(context.Background(), marker, []string{"database_password"})
	if !errors.Is(err, domain.ErrSecretFetchFailed) {
		t.Fatalf("FetchSecret() error = %v, want secret fetch failure", err)
	}
	if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "database_password") {
		t.Fatalf("FetchSecret() error exposes a sensitive marker: %v", err)
	}
}

func TestAWSClient_FetchSecretMissingValuePreservesNotFoundSentinel(t *testing.T) {
	client := &AWSClient{sm: fakeSecretsManager{output: &secretsmanager.GetSecretValueOutput{}}}
	_, err := client.FetchSecret(context.Background(), "customer/production", nil)
	if !errors.Is(err, domain.ErrSecretNotFound) {
		t.Fatalf("FetchSecret() error = %v, want secret not found", err)
	}
}

func TestNewAWSClient_Success(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test-access-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret-key")
	client, err := NewAWSClient(t.Context(), "ap-northeast-1")
	if err != nil {
		t.Fatalf("NewAWSClient() error = %v", err)
	}
	if client == nil || client.sm == nil || client.retryClassifier == nil {
		t.Fatal("NewAWSClient() returned an incomplete client")
	}
}

func TestAWSClient_FetchSecretValues(t *testing.T) {
	tests := []struct {
		name    string
		secret  string
		keys    []string
		want    map[string]string
		wantErr error
	}{
		{
			name:   "all JSON values",
			secret: `{"username":"app","password":"secret"}`,
			want:   map[string]string{"username": "app", "password": "secret"},
		},
		{
			name:   "plain text value",
			secret: "plain-secret",
			want:   map[string]string{"value": "plain-secret"},
		},
		{
			name:   "selected JSON value",
			secret: `{"username":"app","password":"secret"}`,
			keys:   []string{"password"},
			want:   map[string]string{"password": "secret"},
		},
		{
			name:    "missing selected value",
			secret:  `{"username":"app"}`,
			keys:    []string{"password"},
			wantErr: domain.ErrSecretNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &AWSClient{sm: fakeSecretsManager{output: &secretsmanager.GetSecretValueOutput{
				SecretString: aws.String(tt.secret),
			}}}
			got, err := client.FetchSecret(t.Context(), "team/app", tt.keys)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("FetchSecret() error = %v, want %v", err, tt.wantErr)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("FetchSecret() result length = %d, want %d", len(got), len(tt.want))
			}
			for key, wantValue := range tt.want {
				if got[key] != wantValue {
					t.Fatalf("FetchSecret()[%q] = %q, want %q", key, got[key], wantValue)
				}
			}
		})
	}
}

func TestAWSClient_FetchSecretReturnsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	client := &AWSClient{sm: fakeSecretsManager{err: errors.New("backend failure")}}
	_, err := client.FetchSecret(ctx, "team/app", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("FetchSecret() error = %v, want context.Canceled", err)
	}
}
