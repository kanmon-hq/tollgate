package config

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// PathRule はルート配下のサブパスや HTTP メソッドごとに必要なスコープを制御するルール
type PathRule struct {
	Path        string `json:"path"`                  // サブパスパターン (例: "/approve", "/invoices/*", "/admin/**")
	Method      string `json:"method,omitempty"`      // HTTP メソッド (例: "POST", "GET", 空文字時は全メソッド)
	Scope       string `json:"scope"`                 // 要求スコープ (例: "billing:admin")
	Description string `json:"description,omitempty"` // ルール説明 (例: "請求書承認")
}

// RouteConfig は動的ルーティングのルール定義
type RouteConfig struct {
	Prefix          string      `json:"prefix"`                      // マッチさせるパスプレフィックス (例: "/mcp")
	Target          string      `json:"target"`                      // 転送先ベースURL (例: "http://mcp-gateway:8000")
	Scope           string      `json:"scope,omitempty"`             // 必要な API キースコープ (例: "mcp:*")
	StripPrefix     bool        `json:"strip_prefix,omitempty"`      // true の場合、転送時に Prefix を除去する
	RequireTenantID *bool       `json:"require_tenant_id,omitempty"` // サービスキー利用時に X-Tenant-ID を必須とするか (未指定時はグローバル設定)
	PathRules       []*PathRule `json:"path_rules,omitempty"`        // パス・メソッド単位の詳細スコープルール
}

// Config は Tollgate アプリケーション全体の環境設定
type Config struct {
	Port                  string
	DynamoDBEndpoint      string
	DynamoDBTLSServerName string
	AWSRegion             string
	TableName        string
	OpenAPIPath      string
	DocsPath         string
	KeyCacheTTL         time.Duration
	AdminAPIKey         string
	AdminAPIKeyPrevious string
	APIKeyHashSecret    string
	CORSAllowedOrigins []string
	Routes             []*RouteConfig
	ForwardTargetURL   string
	RequireTenantID    bool   // サービスキー利用時の X-Tenant-ID 必須チェック既定値 (default: true)
	DBBackend          string // "dynamodb" (default) | "sqlite" | "cosmosdb" | "firestore"
	SQLitePath       string // default: "./tollgate.db"

	// Cosmos DB 接続設定 (DB_BACKEND=cosmosdb 時)
	CosmosDBEndpoint         string // 例: "https://myaccount.documents.azure.com:443/"
	CosmosDBKey              string // Azure Cosmos DB Primary/Secondary Key
	CosmosDBConnectionString string // 例: "AccountEndpoint=https://...;AccountKey=...;"
	CosmosDBDatabase         string // default: "tollgate"
	CosmosDBContainer        string // default: "api_keys"

	// Firestore 接続設定 (DB_BACKEND=firestore 時)
	FirestoreProjectID  string // Google Cloud Project ID
	FirestoreDatabaseID string // default: "(default)"
	FirestoreCollection string // default: "api_keys"

	RateLimitBackend string // "memory" (default) | "redis" | "valkey" | "two-tier" | "dynamodb"

	// Redis / Valkey 接続設定 (RATE_LIMIT_BACKEND=redis / valkey / two-tier 時)
	RedisURL      string // 例: "redis://localhost:6379/0" (VALKEY_URL または REDIS_URL)
	RedisAddr     string // 例: "redis:6379"
	RedisPassword string // 認証パスワード (不要な場合は空文字)
	RedisDB       int    // 使用する DB 番号 (0-15, デフォルト: 0)
}

// Load は環境変数および設定ファイルから Config を構築する。
func Load() (*Config, error) {
	port := cmp.Or(os.Getenv("PORT"), "8000")
	endpoint := cmp.Or(os.Getenv("DYNAMODB_ENDPOINT"), os.Getenv("AWS_ENDPOINT_URL_DYNAMODB"), os.Getenv("AWS_ENDPOINT_URL"))
	dynamoDBTLSServerName := os.Getenv("DYNAMODB_TLS_SERVER_NAME")
	region := cmp.Or(os.Getenv("AWS_REGION"), "ap-northeast-1")
	tableName := cmp.Or(os.Getenv("DYNAMODB_TABLE_NAME"), "TollgateAPIKeys")
	adminAPIKey := os.Getenv("ADMIN_API_KEY")
	adminAPIKeyPrevious := os.Getenv("ADMIN_API_KEY_PREVIOUS")
	apiKeyHashSecret := os.Getenv("API_KEY_HASH_SECRET")
	if strings.TrimSpace(apiKeyHashSecret) == "" {
		return nil, fmt.Errorf("API_KEY_HASH_SECRET environment variable is required")
	}
	corsAllowedOrigins := parseCORSAllowedOrigins(os.Getenv("CORS_ALLOWED_ORIGINS"))

	// OpenAPI & Docs パス正規化 (空文字でなければ先頭スラッシュ補完)
	openapiPath := normalizePath(os.Getenv("OPENAPI_PATH"))
	docsPath := normalizePath(os.Getenv("DOCS_PATH"))

	// キーキャッシュ TTL (秒単位, 未指定時は 10 秒, 0 で無効化)
	keyCacheTTL := 10 * time.Second
	if ttlStr := os.Getenv("KEY_CACHE_TTL"); ttlStr != "" {
		if sec, err := strconv.Atoi(ttlStr); err == nil {
			if sec <= 0 {
				keyCacheTTL = 0
			} else {
				keyCacheTTL = time.Duration(sec) * time.Second
			}
		}
	}

	// ルート定義の読み込み
	routes, defaultTarget, err := loadRoutes()
	if err != nil {
		return nil, fmt.Errorf("failed to load proxy routes: %w", err)
	}

	requireTenantID := true
	if reqTenantStr := strings.TrimSpace(os.Getenv("REQUIRE_TENANT_ID")); reqTenantStr != "" {
		parsed, err := strconv.ParseBool(reqTenantStr)
		if err != nil {
			return nil, fmt.Errorf("invalid REQUIRE_TENANT_ID %q: %w", reqTenantStr, err)
		}
		requireTenantID = parsed
	}

	// DB バックエンド (dynamodb | sqlite | cosmosdb | firestore, デフォルト: dynamodb)
	dbBackend := strings.ToLower(cmp.Or(os.Getenv("STORAGE_BACKEND"), os.Getenv("DB_BACKEND"), "dynamodb"))
	sqlitePath := cmp.Or(os.Getenv("SQLITE_PATH"), "./tollgate.db")

	cosmosEndpoint := os.Getenv("COSMOSDB_ENDPOINT")
	cosmosKey := os.Getenv("COSMOSDB_KEY")
	cosmosConnStr := os.Getenv("COSMOSDB_CONNECTION_STRING")
	cosmosDB := cmp.Or(os.Getenv("COSMOSDB_DATABASE"), "tollgate")
	cosmosContainer := cmp.Or(os.Getenv("COSMOSDB_CONTAINER"), "api_keys")

	firestoreProjectID := os.Getenv("FIRESTORE_PROJECT_ID")
	firestoreDatabaseID := cmp.Or(os.Getenv("FIRESTORE_DATABASE_ID"), os.Getenv("FIRESTORE_DATABASE"), "(default)")
	firestoreCollection := cmp.Or(os.Getenv("FIRESTORE_COLLECTION"), "api_keys")

	// レートリミットバックエンド (memory | redis | valkey | two-tier | dynamodb, デフォルト: memory)
	rateLimitBackend := strings.ToLower(cmp.Or(os.Getenv("RATE_LIMIT_BACKEND"), "memory"))
	if rateLimitBackend == "two_tier" || rateLimitBackend == "tiered" {
		rateLimitBackend = "two-tier"
	}

	// SQLite の場合は外部依存ゼロ・キャッシュなし・レートリミット memory を強制
	if dbBackend == "sqlite" {
		rateLimitBackend = "memory"
	}

	// Redis / Valkey 接続設定
	redisURL := cmp.Or(os.Getenv("VALKEY_URL"), os.Getenv("REDIS_URL"))
	redisAddr := cmp.Or(os.Getenv("REDIS_ADDR"), "redis:6379")
	redisPassword := os.Getenv("REDIS_PASSWORD")
	redisDB := 0
	if dbStr := os.Getenv("REDIS_DB"); dbStr != "" {
		if db, err := strconv.Atoi(dbStr); err == nil {
			redisDB = db
		}
	}
	if redisURL != "" {
		opts, err := redis.ParseURL(redisURL)
		if err != nil {
			return nil, fmt.Errorf("invalid VALKEY_URL / REDIS_URL: %w", err)
		}
		redisAddr = opts.Addr
		redisPassword = opts.Password
		redisDB = opts.DB
	}

	return &Config{
		Port:                  port,
		DynamoDBEndpoint:      endpoint,
		DynamoDBTLSServerName: dynamoDBTLSServerName,
		AWSRegion:             region,
		TableName:           tableName,
		OpenAPIPath:         openapiPath,
		DocsPath:            docsPath,
		KeyCacheTTL:         keyCacheTTL,
		AdminAPIKey:         adminAPIKey,
		AdminAPIKeyPrevious: adminAPIKeyPrevious,
		APIKeyHashSecret:    apiKeyHashSecret,
		CORSAllowedOrigins:  corsAllowedOrigins,
		Routes:              routes,
		ForwardTargetURL:    defaultTarget,
		RequireTenantID:     requireTenantID,
		DBBackend:           dbBackend,
		SQLitePath:          sqlitePath,
		CosmosDBEndpoint:         cosmosEndpoint,
		CosmosDBKey:              cosmosKey,
		CosmosDBConnectionString: cosmosConnStr,
		CosmosDBDatabase:         cosmosDB,
		CosmosDBContainer:        cosmosContainer,
		FirestoreProjectID:  firestoreProjectID,
		FirestoreDatabaseID: firestoreDatabaseID,
		FirestoreCollection: firestoreCollection,
		RateLimitBackend:    rateLimitBackend,
		RedisURL:            redisURL,
		RedisAddr:           redisAddr,
		RedisPassword:       redisPassword,
		RedisDB:             redisDB,
	}, nil
}

// ValidAdminAPIKeys は ADMIN_API_KEY および ADMIN_API_KEY_PREVIOUS から有効な管理キー一覧を重複除去して返す。
func (c *Config) ValidAdminAPIKeys() []string {
	if c == nil {
		return nil
	}
	return splitUniqueCSV(nil, c.AdminAPIKey, c.AdminAPIKeyPrevious)
}

func normalizePath(p string) string {
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

// parseCORSAllowedOrigins はカンマ区切りの許可オリジン文字列を正規化・重複除去して返す。
func parseCORSAllowedOrigins(raw string) []string {
	return splitUniqueCSV(func(v string) string {
		if v != "*" {
			return strings.TrimRight(v, "/")
		}
		return v
	}, raw)
}

func splitUniqueCSV(normalize func(string) string, raws ...string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, raw := range raws {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		for _, part := range strings.Split(raw, ",") {
			v := strings.TrimSpace(part)
			if normalize != nil {
				v = normalize(v)
			}
			if v == "" {
				continue
			}
			if _, exists := seen[v]; exists {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

func loadRoutes() ([]*RouteConfig, string, error) {
	var routes []*RouteConfig

	// 1. 設定ファイルからの読み込み (ROUTES_CONFIG_FILE)
	if configFile := os.Getenv("ROUTES_CONFIG_FILE"); configFile != "" {
		if data, err := os.ReadFile(configFile); err == nil {
			var parsed []*RouteConfig
			if err := json.Unmarshal(data, &parsed); err == nil {
				routes = append(routes, parsed...)
			} else {
				log.Printf("[tollgate] Warning: failed to parse ROUTES_CONFIG_FILE: %v", err)
			}
		} else {
			log.Printf("[tollgate] Warning: failed to read ROUTES_CONFIG_FILE: %v", err)
		}
	}

	// 2. PROXY_ROUTES JSON 環境変数の読み込み
	if jsonEnv := os.Getenv("PROXY_ROUTES"); jsonEnv != "" {
		var parsed []*RouteConfig
		if err := json.Unmarshal([]byte(jsonEnv), &parsed); err == nil {
			routes = append(routes, parsed...)
		} else {
			log.Printf("[tollgate] Warning: failed to parse PROXY_ROUTES JSON: %v", err)
		}
	}

	defaultTarget := os.Getenv("FORWARD_TARGET_URL")

	return routes, defaultTarget, nil
}
