package dynamodb

import (
	"context"
	"crypto/tls"
	"net/http"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsConfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

// ClientOptions は DynamoDB クライアント初期化時の接続設定。
type ClientOptions struct {
	Region        string
	Endpoint      string
	TLSServerName string
}

// NewClient は設定に応じた DynamoDB クライアントを生成する。
// ローカルエンドポイント指定時でも明示的な AWS 認証環境変数が設定されている場合は
// SigV4 署名用にそれを優先し、未設定時のみ dynamodb-local 互換のダミー認証情報へフォールバックする。
func NewClient(ctx context.Context, opts ClientOptions) (*dynamodb.Client, error) {
	optFns := []func(*awsConfig.LoadOptions) error{
		awsConfig.WithRegion(opts.Region),
	}

	if opts.Endpoint != "" && !hasExplicitAWSCredentials() {
		optFns = append(optFns, awsConfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider("dummy", "dummy", ""),
		))
	}

	if opts.TLSServerName != "" {
		httpClient := awshttp.NewBuildableClient().WithTransportOptions(func(tr *http.Transport) {
			if tr.TLSClientConfig == nil {
				tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
			}
			tr.TLSClientConfig.ServerName = opts.TLSServerName
		})
		optFns = append(optFns, awsConfig.WithHTTPClient(httpClient))
	}

	awsCfg, err := awsConfig.LoadDefaultConfig(ctx, optFns...)
	if err != nil {
		return nil, err
	}

	client := dynamodb.NewFromConfig(awsCfg, func(o *dynamodb.Options) {
		if opts.Endpoint != "" {
			o.BaseEndpoint = aws.String(opts.Endpoint)
		}
	})
	return client, nil
}

func hasExplicitAWSCredentials() bool {
	envKeys := []string{
		"AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_SHARED_CREDENTIALS_FILE",
		"AWS_CONFIG_FILE",
		"AWS_PROFILE",
		"AWS_WEB_IDENTITY_TOKEN_FILE",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI",
	}
	for _, k := range envKeys {
		if os.Getenv(k) != "" {
			return true
		}
	}
	return false
}
