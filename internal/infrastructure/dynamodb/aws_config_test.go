package dynamodb

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

func clearAWSCredentialEnvs(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_SESSION_TOKEN",
		"AWS_SHARED_CREDENTIALS_FILE",
		"AWS_CONFIG_FILE",
		"AWS_PROFILE",
		"AWS_WEB_IDENTITY_TOKEN_FILE",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI",
		"AWS_EC2_METADATA_DISABLED",
		"AWS_CA_BUNDLE",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

func TestNewClient_FallbackDummyCredentialsAndBaseEndpoint(t *testing.T) {
	clearAWSCredentialEnvs(t)

	client, err := NewClient(context.Background(), ClientOptions{
		Region:   "ap-northeast-1",
		Endpoint: "http://dynamodb:8000",
	})
	if err != nil {
		t.Fatalf("NewClient() failed: %v", err)
	}

	opts := client.Options()
	if opts.BaseEndpoint == nil || *opts.BaseEndpoint != "http://dynamodb:8000" {
		t.Fatalf("expected BaseEndpoint=http://dynamodb:8000, got %v", opts.BaseEndpoint)
	}

	creds, err := opts.Credentials.Retrieve(context.Background())
	if err != nil {
		t.Fatalf("Credentials.Retrieve() failed: %v", err)
	}
	if creds.AccessKeyID != "dummy" || creds.SecretAccessKey != "dummy" {
		t.Errorf("expected dummy credentials, got AccessKeyID=%q", creds.AccessKeyID)
	}
}

func TestNewClient_ExplicitSharedCredentialsFile(t *testing.T) {
	clearAWSCredentialEnvs(t)

	tmpDir := t.TempDir()
	credsPath := filepath.Join(tmpDir, "emulator_credentials")
	credsContent := "[default]\naws_access_key_id = EMULATORACCESSKEY\naws_secret_access_key = EMULATORSECRETKEY\n"
	if err := os.WriteFile(credsPath, []byte(credsContent), 0600); err != nil {
		t.Fatalf("failed to write temp credentials file: %v", err)
	}
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", credsPath)

	client, err := NewClient(context.Background(), ClientOptions{
		Region:   "ap-northeast-1",
		Endpoint: "https://127.0.0.1:9297",
	})
	if err != nil {
		t.Fatalf("NewClient() failed: %v", err)
	}

	creds, err := client.Options().Credentials.Retrieve(context.Background())
	if err != nil {
		t.Fatalf("Credentials.Retrieve() failed: %v", err)
	}
	if creds.AccessKeyID != "EMULATORACCESSKEY" || creds.SecretAccessKey != "EMULATORSECRETKEY" {
		t.Errorf("expected EMULATOR credentials, got AccessKeyID=%q", creds.AccessKeyID)
	}
}

func TestNewClient_CustomCABundleAndTLSServerName(t *testing.T) {
	clearAWSCredentialEnvs(t)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate CA key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName: "Test Emulator CA",
		},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("failed to create CA cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("failed to parse CA cert: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate server key: %v", err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject: pkix.Name{
			CommonName: "localhost",
		},
		NotBefore:   time.Now().Add(-time.Hour),
		NotAfter:    time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		// 意図的に DNS:localhost のみに限定し、127.0.0.1 接続時に TLSServerName が必要になる状況を再現
		DNSNames: []string{"localhost"},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("failed to create server cert: %v", err)
	}
	serverCert := tls.Certificate{
		Certificate: [][]byte{serverDER},
		PrivateKey:  serverKey,
	}

	var authHeader string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		MinVersion:   tls.VersionTLS12,
	}
	srv.StartTLS()
	defer srv.Close()

	tmpDir := t.TempDir()
	caPath := filepath.Join(tmpDir, "ca.pem")
	if err := os.WriteFile(caPath, caPEM, 0600); err != nil {
		t.Fatalf("failed to write CA bundle: %v", err)
	}
	credsPath := filepath.Join(tmpDir, "emulator_credentials")
	if err := os.WriteFile(credsPath, []byte("[default]\naws_access_key_id = EMULATOR123\naws_secret_access_key = SECRET123\n"), 0600); err != nil {
		t.Fatalf("failed to write credentials: %v", err)
	}

	t.Setenv("AWS_CA_BUNDLE", caPath)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", credsPath)

	// 1. TLSServerName 未指定時は 127.0.0.1 が SAN (localhost) と一致せず失敗することを確認
	clientNoSNI, err := NewClient(context.Background(), ClientOptions{
		Region:   "ap-northeast-1",
		Endpoint: srv.URL,
	})
	if err != nil {
		t.Fatalf("NewClient() without TLSServerName failed: %v", err)
	}
	if _, err := clientNoSNI.DescribeTable(context.Background(), &dynamodb.DescribeTableInput{
		TableName: aws.String("TollgateAPIKeys"),
	}); err == nil {
		t.Fatalf("expected TLS hostname verification error when TLSServerName is empty, got nil")
	}

	// 2. TLSServerName=localhost 指定時は AWS_CA_BUNDLE による CA 検証と ServerName 一致の両方を通過することを確認
	client, err := NewClient(context.Background(), ClientOptions{
		Region:        "ap-northeast-1",
		Endpoint:      srv.URL,
		TLSServerName: "localhost",
	})
	if err != nil {
		t.Fatalf("NewClient() with TLSServerName failed: %v", err)
	}
	if _, err := client.DescribeTable(context.Background(), &dynamodb.DescribeTableInput{
		TableName: aws.String("TollgateAPIKeys"),
	}); err != nil {
		t.Fatalf("DescribeTable() with AWS_CA_BUNDLE and TLSServerName failed: %v", err)
	}
	if !strings.Contains(authHeader, "EMULATOR123") {
		t.Errorf("expected SigV4 Authorization header to use EMULATOR123, got %q", authHeader)
	}
}
