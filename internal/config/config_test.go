package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func clearConfigEnvs(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"PORT",
		"DYNAMODB_ENDPOINT",
		"AWS_ENDPOINT_URL_DYNAMODB",
		"AWS_ENDPOINT_URL",
		"DYNAMODB_TLS_SERVER_NAME",
		"AWS_REGION",
		"DYNAMODB_TABLE_NAME",
		"ADMIN_API_KEY",
		"OPENAPI_PATH",
		"DOCS_PATH",
		"KEY_CACHE_TTL",
		"STORAGE_BACKEND",
		"DB_BACKEND",
		"SQLITE_PATH",
		"COSMOSDB_ENDPOINT",
		"COSMOSDB_KEY",
		"COSMOSDB_DATABASE",
		"COSMOSDB_CONTAINER",
		"FIRESTORE_PROJECT_ID",
		"FIRESTORE_DATABASE_ID",
		"FIRESTORE_COLLECTION",
		"RATE_LIMIT_BACKEND",
		"VALKEY_URL",
		"REDIS_URL",
		"REDIS_ADDR",
		"REDIS_PASSWORD",
		"REDIS_DB",
		"ROUTES_CONFIG_FILE",
		"PROXY_ROUTES",
		"FORWARD_TARGET_URL",
	} {
		t.Setenv(k, "")
	}
}

func TestNormalizePath(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"", ""},
		{"/openapi.json", "/openapi.json"},
		{"openapi.json", "/openapi.json"},
		{"/docs", "/docs"},
		{"docs", "/docs"},
	}

	for _, tt := range tests {
		actual := normalizePath(tt.input)
		if actual != tt.expected {
			t.Errorf("normalizePath(%q) = %q, want %q", tt.input, actual, tt.expected)
		}
	}
}

func TestLoad_DefaultAndPath(t *testing.T) {
	clearConfigEnvs(t)
	t.Setenv("OPENAPI_PATH", "/openapi.json")
	t.Setenv("DOCS_PATH", "docs")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}

	if cfg.OpenAPIPath != "/openapi.json" {
		t.Errorf("expected /openapi.json, got %s", cfg.OpenAPIPath)
	}
	if cfg.DocsPath != "/docs" {
		t.Errorf("expected /docs, got %s", cfg.DocsPath)
	}
}

func TestLoad_CustomConfigurations(t *testing.T) {
	clearConfigEnvs(t)
	t.Setenv("PORT", "9000")
	t.Setenv("STORAGE_BACKEND", "cosmosdb")
	t.Setenv("COSMOSDB_ENDPOINT", "https://test.documents.azure.com:443/")
	t.Setenv("COSMOSDB_KEY", "primary-key")
	t.Setenv("COSMOSDB_DATABASE", "custom_db")
	t.Setenv("COSMOSDB_CONTAINER", "custom_container")
	t.Setenv("RATE_LIMIT_BACKEND", "two-tier")
	t.Setenv("REDIS_ADDR", "localhost:6380")
	t.Setenv("REDIS_DB", "2")
	t.Setenv("KEY_CACHE_TTL", "30")
	t.Setenv("PROXY_ROUTES", `[{"prefix":"/test","target":"http://test-svc:8080","strip_prefix":true}]`)
	t.Setenv("FORWARD_TARGET_URL", "http://fallback:8080")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if cfg.Port != "9000" {
		t.Errorf("expected Port=9000, got %s", cfg.Port)
	}
	if cfg.DBBackend != "cosmosdb" {
		t.Errorf("expected DBBackend=cosmosdb, got %s", cfg.DBBackend)
	}
	if cfg.CosmosDBEndpoint != "https://test.documents.azure.com:443/" {
		t.Errorf("expected CosmosDBEndpoint match, got %s", cfg.CosmosDBEndpoint)
	}
	if cfg.RateLimitBackend != "two-tier" {
		t.Errorf("expected RateLimitBackend=two-tier, got %s", cfg.RateLimitBackend)
	}
	if cfg.KeyCacheTTL != 30*time.Second {
		t.Errorf("expected KeyCacheTTL=30s, got %v", cfg.KeyCacheTTL)
	}
	if len(cfg.Routes) != 1 || cfg.Routes[0].Prefix != "/test" {
		t.Errorf("expected 1 route with prefix /test")
	}
	if cfg.ForwardTargetURL != "http://fallback:8080" {
		t.Errorf("expected ForwardTargetURL match")
	}
}

func TestLoad_FirestoreAndRoutesFile(t *testing.T) {
	clearConfigEnvs(t)
	tmpDir := t.TempDir()
	routeFile := filepath.Join(tmpDir, "routes.json")
	_ = os.WriteFile(routeFile, []byte(`[{"prefix":"/file-route","target":"http://file-svc:80"}]`), 0644)

	t.Setenv("STORAGE_BACKEND", "firestore")
	t.Setenv("FIRESTORE_PROJECT_ID", "my-project")
	t.Setenv("RATE_LIMIT_BACKEND", "memory")
	t.Setenv("ROUTES_CONFIG_FILE", routeFile)
	t.Setenv("KEY_CACHE_TTL", "0")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if cfg.DBBackend != "firestore" || cfg.FirestoreProjectID != "my-project" {
		t.Errorf("unexpected firestore config: %+v", cfg)
	}
	if cfg.RateLimitBackend != "memory" {
		t.Errorf("expected RateLimitBackend=memory, got %s", cfg.RateLimitBackend)
	}
	if cfg.KeyCacheTTL != 0 {
		t.Errorf("expected KeyCacheTTL=0, got %v", cfg.KeyCacheTTL)
	}
	if len(cfg.Routes) != 1 || cfg.Routes[0].Prefix != "/file-route" {
		t.Errorf("expected routes from file, got %+v", cfg.Routes)
	}
}

func TestLoad_DynamoDBTableNameAndValkeyURL(t *testing.T) {
	clearConfigEnvs(t)
	t.Setenv("DYNAMODB_TABLE_NAME", "CustomKeysTable")
	t.Setenv("VALKEY_URL", "redis://:secretpass@127.0.0.1:6390/3")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if cfg.TableName != "CustomKeysTable" {
		t.Errorf("expected TableName=CustomKeysTable, got %s", cfg.TableName)
	}
	if cfg.RedisAddr != "127.0.0.1:6390" {
		t.Errorf("expected RedisAddr=127.0.0.1:6390, got %s", cfg.RedisAddr)
	}
	if cfg.RedisPassword != "secretpass" {
		t.Errorf("expected RedisPassword=secretpass, got %s", cfg.RedisPassword)
	}
	if cfg.RedisDB != 3 {
		t.Errorf("expected RedisDB=3, got %d", cfg.RedisDB)
	}
}

func TestLoad_DynamoDBEndpointPriorityAndTLSServerName(t *testing.T) {
	clearConfigEnvs(t)
	t.Run("AWS_ENDPOINT_URL fallback", func(t *testing.T) {
		t.Setenv("DYNAMODB_ENDPOINT", "")
		t.Setenv("AWS_ENDPOINT_URL_DYNAMODB", "")
		t.Setenv("AWS_ENDPOINT_URL", "https://127.0.0.1:9297")
		t.Setenv("DYNAMODB_TLS_SERVER_NAME", "localhost")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if cfg.DynamoDBEndpoint != "https://127.0.0.1:9297" {
			t.Errorf("expected DynamoDBEndpoint=https://127.0.0.1:9297, got %s", cfg.DynamoDBEndpoint)
		}
		if cfg.DynamoDBTLSServerName != "localhost" {
			t.Errorf("expected DynamoDBTLSServerName=localhost, got %s", cfg.DynamoDBTLSServerName)
		}
	})

	t.Run("AWS_ENDPOINT_URL_DYNAMODB overrides AWS_ENDPOINT_URL", func(t *testing.T) {
		t.Setenv("DYNAMODB_ENDPOINT", "")
		t.Setenv("AWS_ENDPOINT_URL_DYNAMODB", "https://ddb-specific:9297")
		t.Setenv("AWS_ENDPOINT_URL", "https://127.0.0.1:9297")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if cfg.DynamoDBEndpoint != "https://ddb-specific:9297" {
			t.Errorf("expected DynamoDBEndpoint=https://ddb-specific:9297, got %s", cfg.DynamoDBEndpoint)
		}
	})

	t.Run("DYNAMODB_ENDPOINT overrides all", func(t *testing.T) {
		t.Setenv("DYNAMODB_ENDPOINT", "http://dynamodb:8000")
		t.Setenv("AWS_ENDPOINT_URL_DYNAMODB", "https://ddb-specific:9297")
		t.Setenv("AWS_ENDPOINT_URL", "https://127.0.0.1:9297")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if cfg.DynamoDBEndpoint != "http://dynamodb:8000" {
			t.Errorf("expected DynamoDBEndpoint=http://dynamodb:8000, got %s", cfg.DynamoDBEndpoint)
		}
	})
}
