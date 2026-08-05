package infra

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"vault-agent/internal/syncer/domain"
)

type fakeSecretsManager struct {
	output *secretsmanager.GetSecretValueOutput
	err    error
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
