// Package infra 提供 AWSClient 實作，用於從 AWS Secrets Manager 讀取機密資料。
package infra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsretry "github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/vincent119/zlogger"

	"vault-agent/internal/syncer/domain"
)

// AWSClient 實作 domain.SecretFetcher 介面，從 AWS Secrets Manager 讀取機密資料。
type AWSClient struct {
	sm              secretsManagerAPI
	retryClassifier interface{ IsErrorRetryable(error) bool }
}

type secretsManagerAPI interface {
	GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// NewAWSClient 建立一個 AWS Secrets Manager Client，Region 由環境變數或 config 決定。
func NewAWSClient(ctx context.Context, region string) (*AWSClient, error) {
	cfg, err := loadAWSConfig(ctx, region)
	if err != nil {
		zlogger.Error("aws client create failed", zlogger.String("error.category", "client_initialization_failed"))
		return nil, fmt.Errorf("aws client initialization failed")
	}
	zlogger.Info("aws client created", zlogger.String("aws.region", region))
	return &AWSClient{sm: secretsmanager.NewFromConfig(cfg), retryClassifier: awsretry.NewStandard()}, nil
}

func loadAWSConfig(ctx context.Context, region string) (aws.Config, error) {
	return config.LoadDefaultConfig(ctx,
		config.WithRegion(region),
		config.WithRetryMaxAttempts(1),
	)
}

// FetchSecret 從 AWS Secrets Manager 讀取機密，secret 值通常為 JSON 格式。
// 若 keys 為空則回傳解析後的所有 key-value pairs；否則僅回傳指定 keys。
func (ac *AWSClient) FetchSecret(ctx context.Context, path string, keys []string) (map[string]string, error) {
	zlogger.DebugContext(ctx, "aws fetching secret", zlogger.Int("secret.keys_count", len(keys)))
	out, err := ac.sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: aws.String(path),
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		zlogger.WarnContext(ctx, "aws fetch secret failed", zlogger.String("error.category", "secret_fetch_failed"))
		var notFound *types.ResourceNotFoundException
		if errors.As(err, &notFound) {
			return nil, domain.ErrSecretNotFound
		}
		classifier := ac.retryClassifier
		if classifier == nil {
			classifier = awsretry.NewStandard()
		}
		if classifier.IsErrorRetryable(err) {
			return nil, domain.ErrSecretFetchRetryable
		}
		return nil, domain.ErrSecretFetchFailed
	}
	if out.SecretString == nil {
		zlogger.WarnContext(ctx, "aws secret not found", zlogger.String("error.category", "secret_not_found"))
		return nil, domain.ErrSecretNotFound
	}

	// 解析 JSON 格式的 SecretString
	raw := make(map[string]string)
	if err := json.Unmarshal([]byte(*out.SecretString), &raw); err != nil {
		// 若非 JSON，則整個 value 以 "value" key 回傳
		raw["value"] = *out.SecretString
	}

	if len(keys) == 0 {
		zlogger.DebugContext(ctx, "aws return all keys from secret", zlogger.Int("returned_keys_count", len(raw)))
		return raw, nil
	}

	result := make(map[string]string, len(keys))
	for _, k := range keys {
		v, ok := raw[k]
		if !ok {
			return nil, domain.ErrSecretNotFound
		}
		result[k] = v
	}
	zlogger.DebugContext(ctx, "aws return requested keys from secret", zlogger.Int("returned_keys_count", len(result)))
	return result, nil
}
