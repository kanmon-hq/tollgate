package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kanmon-hq/tollgate/internal/domain/entity"
	"github.com/kanmon-hq/tollgate/internal/infrastructure/ratelimit"
	"github.com/kanmon-hq/tollgate/internal/usecase"
)

type mockKeyRepo struct {
	keys map[string]*entity.APIKey
}

func (m *mockKeyRepo) PutKey(ctx context.Context, key *entity.APIKey) error { return nil }
func (m *mockKeyRepo) GetKeyByHash(ctx context.Context, keyHash string) (*entity.APIKey, error) {
	if k, ok := m.keys[keyHash]; ok {
		return k, nil
	}
	return nil, nil
}
func (m *mockKeyRepo) GetKeyByID(ctx context.Context, keyID string) (*entity.APIKey, error) {
	return nil, nil
}
func (m *mockKeyRepo) ListKeysByTenant(ctx context.Context, tenantID string) ([]*entity.APIKey, error) {
	return nil, nil
}
func (m *mockKeyRepo) ListKeys(ctx context.Context, params entity.ListKeysParams) (*entity.ListKeysResult, error) {
	return &entity.ListKeysResult{Keys: []*entity.APIKey{}}, nil
}
func (m *mockKeyRepo) UpdateKeyStatus(ctx context.Context, keyHash string, status entity.KeyStatus, isActive bool) error {
	return nil
}
func (m *mockKeyRepo) UpdateKeySettings(ctx context.Context, keyHash string, input entity.UpdateKeyInput) (*entity.APIKey, error) {
	return nil, nil
}
func (m *mockKeyRepo) RotateKey(ctx context.Context, params entity.RotateKeyParams) (*entity.APIKey, error) {
	return nil, nil
}
func (m *mockKeyRepo) DeleteKey(ctx context.Context, keyHash string) error { return nil }
func (m *mockKeyRepo) IncrementMonthlyUsage(ctx context.Context, keyHash string, month string, increment int64) (int64, error) {
	return 1, nil
}
func (m *mockKeyRepo) UpdateLastUsedAt(ctx context.Context, keyHash string, lastUsed time.Time) error {
	return nil
}
func (m *mockKeyRepo) Ping(ctx context.Context) error { return nil }
func (m *mockKeyRepo) GetStats(ctx context.Context, tenantID, serviceID string) (*entity.KeyStats, error) {
	return &entity.KeyStats{}, nil
}
func (m *mockKeyRepo) RevokeKeysByTenantID(ctx context.Context, tenantID string) (int, error) {
	return 0, nil
}

func setupTestMultiProxy(t *testing.T, routes []*RouteConfig, defaultBackend http.HandlerFunc) (*MultiTargetProxy, *mockKeyRepo) {
	repo := &mockKeyRepo{keys: make(map[string]*entity.APIKey)}
	limiter := ratelimit.NewInMemoryRateLimiter(time.Minute)
	vUsecase := usecase.NewVerifyUsecase(repo, limiter, testHashSecret)

	var defURL string
	if defaultBackend != nil {
		ts := httptest.NewServer(defaultBackend)
		t.Cleanup(ts.Close)
		defURL = ts.URL
	}

	proxy, err := NewMultiTargetProxy(routes, defURL, vUsecase)
	if err != nil {
		t.Fatalf("failed to create MultiTargetProxy: %v", err)
	}

	return proxy, repo
}

func TestMultiTargetProxy_RoutingAndStripPrefix(t *testing.T) {
	var llmReceivedPath, mcpReceivedPath, aiReceivedPath string

	llmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmReceivedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(llmServer.Close)

	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mcpReceivedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mcpServer.Close)

	aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aiReceivedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(aiServer.Close)

	routes := []*RouteConfig{
		{Prefix: "/llm", Target: llmServer.URL, Scope: "llm:*", StripPrefix: true},
		{Prefix: "/mcp", Target: mcpServer.URL, Scope: "mcp:*", StripPrefix: true},
		{Prefix: "/ai", Target: aiServer.URL, Scope: "ai:*", StripPrefix: true},
	}

	proxy, repo := setupTestMultiProxy(t, routes, nil)

	// 万能キー (全スコープ許可)
	rawKey := "tlge-live-allpowerfull1234567890"
	repo.keys[mustHashKey(t, rawKey)] = &entity.APIKey{
		KeyID:        "key-admin",
		TenantID:     "tenant-all",
		IsActive:     true,
		Status:       entity.StatusActive,
		Scopes:       []string{"*"},
		RateLimitRPM: 1000,
	}

	// 1. /llm/v1/chat/completions -> llmServer に /v1/chat/completions として届く
	req1 := httptest.NewRequest("POST", "/llm/v1/chat/completions", nil)
	req1.Header.Set("Authorization", "Bearer "+rawKey)
	rec1 := httptest.NewRecorder()
	proxy.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Errorf("/llm request failed with status: %d", rec1.Code)
	}
	if llmReceivedPath != "/v1/chat/completions" {
		t.Errorf("expected stripped path '/v1/chat/completions', got: %s", llmReceivedPath)
	}

	// 2. /mcp/tools/list -> mcpServer に /tools/list として届く
	req2 := httptest.NewRequest("GET", "/mcp/tools/list", nil)
	req2.Header.Set("X-API-Key", rawKey)
	rec2 := httptest.NewRecorder()
	proxy.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Errorf("/mcp request failed with status: %d", rec2.Code)
	}
	if mcpReceivedPath != "/tools/list" {
		t.Errorf("expected stripped path '/tools/list', got: %s", mcpReceivedPath)
	}

	// 3. /ai/workflows/run -> aiServer に /workflows/run として届く
	req3 := httptest.NewRequest("POST", "/ai/workflows/run", nil)
	req3.Header.Set("Authorization", "Bearer "+rawKey)
	rec3 := httptest.NewRecorder()
	proxy.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Errorf("/ai request failed with status: %d", rec3.Code)
	}
	if aiReceivedPath != "/workflows/run" {
		t.Errorf("expected stripped path '/workflows/run', got: %s", aiReceivedPath)
	}
}

func TestMultiTargetProxy_ScopeEnforcement(t *testing.T) {
	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mcpServer.Close)

	routes := []*RouteConfig{
		{Prefix: "/mcp", Target: mcpServer.URL, Scope: "mcp:*", StripPrefix: true},
	}

	proxy, repo := setupTestMultiProxy(t, routes, nil)

	// llm:* のみを持つキー (mcp:* を持たない)
	llmOnlyKey := "tlge-live-llmonly1234567890abcdef"
	repo.keys[mustHashKey(t, llmOnlyKey)] = &entity.APIKey{
		KeyID:        "key-llm",
		TenantID:     "tenant-llm",
		IsActive:     true,
		Status:       entity.StatusActive,
		Scopes:       []string{"llm:*"},
		RateLimitRPM: 100,
	}

	// /mcp を叩く -> 403 Forbidden になるべき
	req := httptest.NewRequest("GET", "/mcp/tools", nil)
	req.Header.Set("Authorization", "Bearer "+llmOnlyKey)
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("expected status %d (Forbidden) for scope mismatch, got: %d", http.StatusForbidden, rec.Code)
	}
}

func TestMultiTargetProxy_NotFoundWhenNoRouteMatches(t *testing.T) {
	routes := []*RouteConfig{
		{Prefix: "/llm", Target: "http://dummy", Scope: "llm:*"},
	}
	proxy, _ := setupTestMultiProxy(t, routes, nil)

	req := httptest.NewRequest("GET", "/unknown/service", nil)
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("expected status %d for unmapped route, got: %d", http.StatusNotFound, rec.Code)
	}
}

func TestMultiTargetProxy_matchRoute(t *testing.T) {
	routes := []*RouteConfig{
		{Prefix: "/api", Target: "http://dummy-api"},
		{Prefix: "/api/v1", Target: "http://dummy-api-v1"},
		{Prefix: "/auth", Target: "http://dummy-auth"},
	}

	proxy, _ := setupTestMultiProxy(t, routes, nil)

	tests := []struct {
		name           string
		path           string
		expectedPrefix string // 期待される Prefix (マッチしない場合は空文字列)
	}{
		{
			name:           "Exact match",
			path:           "/api",
			expectedPrefix: "/api",
		},
		{
			name:           "Prefix match with slash",
			path:           "/api/users",
			expectedPrefix: "/api",
		},
		{
			name:           "Longest prefix match",
			path:           "/api/v1/users",
			expectedPrefix: "/api/v1",
		},
		{
			name:           "No match for overlapping name without slash",
			path:           "/api-docs",
			expectedPrefix: "", // マッチしない
		},
		{
			name:           "No match for completely unknown paths",
			path:           "/unknown/service",
			expectedPrefix: "", // マッチしない
		},
		{
			name:           "Exact match for another route",
			path:           "/auth",
			expectedPrefix: "/auth",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			route := proxy.matchRoute(tc.path)
			if tc.expectedPrefix == "" {
				if route != nil {
					t.Errorf("expected no match, but got route with prefix %q", route.config.Prefix)
				}
			} else {
				if route == nil {
					t.Errorf("expected route with prefix %q, but got nil", tc.expectedPrefix)
				} else if route.config.Prefix != tc.expectedPrefix {
					t.Errorf("expected route with prefix %q, but got %q", tc.expectedPrefix, route.config.Prefix)
				}
			}
		})
	}
}

func TestMultiTargetProxy_TenantResolutionAndConflictValidation(t *testing.T) {
	var receivedTenantID, receivedServiceID string

	backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedTenantID = r.Header.Get("X-Tenant-ID")
		receivedServiceID = r.Header.Get("X-Service-ID")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backendServer.Close)

	routes := []*RouteConfig{
		{Prefix: "/llm", Target: backendServer.URL, Scope: "llm:*"},
	}
	proxy, repo := setupTestMultiProxy(t, routes, nil)

	// テナント固定キー
	tenantKey := "tlge-live-tenantkey1234567890abcdef"
	repo.keys[mustHashKey(t, tenantKey)] = &entity.APIKey{
		KeyID:        "key-tenant-1",
		KeyPrefix:    "tlge-live-tena",
		TenantID:     "tenant-corp-a",
		ServiceID:    "service-corp",
		IsActive:     true,
		Status:       entity.StatusActive,
		Scopes:       []string{"llm:*"},
		RateLimitRPM: 100,
	}

	// サービスキー (TenantID なし)
	serviceKey := "tlge-live-servicekey1234567890abcdef"
	repo.keys[mustHashKey(t, serviceKey)] = &entity.APIKey{
		KeyID:        "key-service-1",
		KeyPrefix:    "tlge-live-serv",
		TenantID:     "",
		ServiceID:    "multi-tenant-saas",
		IsActive:     true,
		Status:       entity.StatusActive,
		Scopes:       []string{"llm:*"},
		RateLimitRPM: 100,
	}

	t.Run("TenantKey without X-Tenant-ID header succeeds and injects key's TenantID", func(t *testing.T) {
		receivedTenantID = ""
		receivedServiceID = ""

		req := httptest.NewRequest("POST", "/llm/v1/chat", nil)
		req.Header.Set("Authorization", "Bearer "+tenantKey)
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d (body: %s)", rec.Code, rec.Body.String())
		}
		if receivedTenantID != "tenant-corp-a" {
			t.Errorf("expected TenantID 'tenant-corp-a', got %q", receivedTenantID)
		}
		if receivedServiceID != "service-corp" {
			t.Errorf("expected ServiceID 'service-corp', got %q", receivedServiceID)
		}
	})

	t.Run("TenantKey with matching X-Tenant-ID header succeeds", func(t *testing.T) {
		receivedTenantID = ""

		req := httptest.NewRequest("POST", "/llm/v1/chat", nil)
		req.Header.Set("Authorization", "Bearer "+tenantKey)
		req.Header.Set("X-Tenant-ID", "tenant-corp-a")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d", rec.Code)
		}
		if receivedTenantID != "tenant-corp-a" {
			t.Errorf("expected TenantID 'tenant-corp-a', got %q", receivedTenantID)
		}
	})

	t.Run("TenantKey with conflicting X-Tenant-ID header returns 403 Forbidden", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/llm/v1/chat", nil)
		req.Header.Set("Authorization", "Bearer "+tenantKey)
		req.Header.Set("X-Tenant-ID", "tenant-corp-b")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected status 403 Forbidden, got %d (body: %s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("ServiceKey with X-Tenant-ID header forwards dynamic tenant and injects ServiceID", func(t *testing.T) {
		receivedTenantID = ""
		receivedServiceID = ""

		req := httptest.NewRequest("POST", "/llm/v1/chat", nil)
		req.Header.Set("Authorization", "Bearer "+serviceKey)
		req.Header.Set("X-Tenant-ID", "customer-dynamic-999")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d (body: %s)", rec.Code, rec.Body.String())
		}
		if receivedTenantID != "customer-dynamic-999" {
			t.Errorf("expected TenantID 'customer-dynamic-999', got %q", receivedTenantID)
		}
		if receivedServiceID != "multi-tenant-saas" {
			t.Errorf("expected ServiceID 'multi-tenant-saas', got %q", receivedServiceID)
		}
	})

	t.Run("ServiceKey without X-Tenant-ID header returns 400 Bad Request", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/llm/v1/chat", nil)
		req.Header.Set("Authorization", "Bearer "+serviceKey)
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected status 400 Bad Request, got %d (body: %s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("Conflicting X-Service-ID header returns 403 Forbidden", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/llm/v1/chat", nil)
		req.Header.Set("Authorization", "Bearer "+tenantKey)
		req.Header.Set("X-Service-ID", "different-service")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected status 403 Forbidden, got %d (body: %s)", rec.Code, rec.Body.String())
		}
	})
}

func TestMultiTargetProxy_UserContextHeadersAndRequestID(t *testing.T) {
	var receivedUserID, receivedSignature, receivedReqID string

	backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedUserID = r.Header.Get("X-User-Id")
		receivedSignature = r.Header.Get("X-Signature")
		receivedReqID = r.Header.Get("X-Request-Id")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backendServer.Close)

	routes := []*RouteConfig{
		{Prefix: "/api", Target: backendServer.URL, Scope: "api:*", StripPrefix: true},
	}
	proxy, repo := setupTestMultiProxy(t, routes, nil)

	tenantKey := "tlge-live-tenant11111111111111111"
	tenantHash := mustHashKey(t, tenantKey)
	repo.keys[tenantHash] = &entity.APIKey{
		KeyID:        "key-tenant-1",
		KeyPrefix:    "tlge-live-ten1",
		TenantID:     "tenant-alpha",
		ServiceID:    "service-main",
		Scopes:       []string{"api:*"},
		Status:       entity.StatusActive,
		IsActive:     true,
		RateLimitRPM: 1000,
	}

	serviceKey := "tlge-live-service2222222222222222"
	serviceHash := mustHashKey(t, serviceKey)
	repo.keys[serviceHash] = &entity.APIKey{
		KeyID:        "key-service-1",
		KeyPrefix:    "tlge-live-svc1",
		TenantID:     "", // サービスキー (動的マルチテナント)
		ServiceID:    "service-main",
		Scopes:       []string{"api:*"},
		Status:       entity.StatusActive,
		IsActive:     true,
		RateLimitRPM: 1000,
	}

	t.Run("TenantKey strips user context headers (X-User-Id, X-Signature) to prevent spoofing", func(t *testing.T) {
		receivedUserID = ""
		receivedSignature = ""
		receivedReqID = ""

		req := httptest.NewRequest("POST", "/api/v1/test", nil)
		req.Header.Set("Authorization", "Bearer "+tenantKey)
		req.Header.Set("X-User-Id", "malicious-spoofed-user")
		req.Header.Set("X-Signature", "fake-signature")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if receivedUserID != "" {
			t.Errorf("expected X-User-Id to be stripped for tenant key, but got %q", receivedUserID)
		}
		if receivedSignature != "" {
			t.Errorf("expected X-Signature to be stripped for tenant key, but got %q", receivedSignature)
		}
		// X-Request-Id は自動生成され設定されていること
		if receivedReqID == "" {
			t.Errorf("expected X-Request-Id to be generated")
		}
		if rec.Header().Get("X-Request-Id") != receivedReqID {
			t.Errorf("expected response X-Request-Id to match forwarded, got %q vs %q",
				rec.Header().Get("X-Request-Id"), receivedReqID)
		}
	})

	t.Run("ServiceKey forwards user context headers intact", func(t *testing.T) {
		receivedUserID = ""
		receivedSignature = ""
		receivedReqID = ""

		req := httptest.NewRequest("POST", "/api/v1/test", nil)
		req.Header.Set("Authorization", "Bearer "+serviceKey)
		req.Header.Set("X-Tenant-ID", "tenant-alpha")
		req.Header.Set("X-User-Id", "legit-bff-user-42")
		req.Header.Set("X-Signature", "valid-hmac-sig")
		req.Header.Set("X-Request-Id", "trace-id-xyz-123")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if receivedUserID != "legit-bff-user-42" {
			t.Errorf("expected X-User-Id to be preserved for service key, got %q", receivedUserID)
		}
		if receivedSignature != "valid-hmac-sig" {
			t.Errorf("expected X-Signature to be preserved for service key, got %q", receivedSignature)
		}
		if receivedReqID != "trace-id-xyz-123" {
			t.Errorf("expected existing X-Request-Id to be preserved, got %q", receivedReqID)
		}
		if rec.Header().Get("X-Request-Id") != "trace-id-xyz-123" {
			t.Errorf("expected response header to have trace-id-xyz-123, got %q", rec.Header().Get("X-Request-Id"))
		}
	})

	t.Run("PathRules: path and method based scope restrictions", func(t *testing.T) {
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer backend.Close()

		routes := []*RouteConfig{
			{
				Prefix: "/billing",
				Target: backend.URL,
				Scope:  "billing:*",
				PathRules: []*PathRule{
					{Path: "/approve", Method: "POST", Scope: "billing:admin", Description: "Approve payment"},
					{Path: "/invoices/*", Method: "GET", Scope: "billing:read", Description: "Read invoice"},
				},
			},
		}

		proxy, repo := setupTestMultiProxy(t, routes, nil)

		// 1. read-only key
		readKey := "tlge-live-readonly1234567890123"
		repo.keys[mustHashKey(t, readKey)] = &entity.APIKey{
			KeyID:        "key-read",
			ServiceID:    "billing",
			TenantID:     "t-1",
			IsActive:     true,
			Status:       entity.StatusActive,
			Scopes:       []string{"billing:read"},
			RateLimitRPM: 100,
		}

		// 2. admin key
		adminKey := "tlge-live-admin1234567890123456"
		repo.keys[mustHashKey(t, adminKey)] = &entity.APIKey{
			KeyID:        "key-admin",
			ServiceID:    "billing",
			TenantID:     "t-1",
			IsActive:     true,
			Status:       entity.StatusActive,
			Scopes:       []string{"billing:admin"},
			RateLimitRPM: 100,
		}

		// Read key accessing GET /billing/invoices/100 -> should succeed (200)
		req1 := httptest.NewRequest("GET", "/billing/invoices/100", nil)
		req1.Header.Set("Authorization", "Bearer "+readKey)
		rec1 := httptest.NewRecorder()
		proxy.ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusOK {
			t.Errorf("expected 200 for readKey on GET /billing/invoices/100, got %d", rec1.Code)
		}

		// Read key accessing POST /billing/approve -> should fail (403 forbidden)
		req2 := httptest.NewRequest("POST", "/billing/approve", nil)
		req2.Header.Set("Authorization", "Bearer "+readKey)
		rec2 := httptest.NewRecorder()
		proxy.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusForbidden {
			t.Errorf("expected 403 for readKey on POST /billing/approve, got %d", rec2.Code)
		}

		// Admin key accessing POST /billing/approve -> should succeed (200)
		req3 := httptest.NewRequest("POST", "/billing/approve", nil)
		req3.Header.Set("Authorization", "Bearer "+adminKey)
		rec3 := httptest.NewRecorder()
		proxy.ServeHTTP(rec3, req3)
		if rec3.Code != http.StatusOK {
			t.Errorf("expected 200 for adminKey on POST /billing/approve, got %d", rec3.Code)
		}

		// Admin key accessing GET /billing/invoices/100 -> should fail (403, lacks billing:read)
		req4 := httptest.NewRequest("GET", "/billing/invoices/100", nil)
		req4.Header.Set("Authorization", "Bearer "+adminKey)
		rec4 := httptest.NewRecorder()
		proxy.ServeHTTP(rec4, req4)
		if rec4.Code != http.StatusForbidden {
			t.Errorf("expected 403 for adminKey on GET /billing/invoices/100, got %d", rec4.Code)
		}
	})
}

func TestMultiTargetProxy_RequireTenantIDOption(t *testing.T) {
	var receivedHeaders http.Header
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backend.Close)

	boolPtr := func(b bool) *bool { return &b }

	t.Run("per-route require_tenant_id=false allows service key without X-Tenant-ID", func(t *testing.T) {
		routes := []*RouteConfig{
			{Prefix: "/master", Target: backend.URL, Scope: "master:*", RequireTenantID: boolPtr(false)},
			{Prefix: "/strict", Target: backend.URL, Scope: "strict:*"},
		}
		proxy, repo := setupTestMultiProxy(t, routes, nil)

		svcKey := "tlge-live-svcnontenant1234567890"
		repo.keys[mustHashKey(t, svcKey)] = &entity.APIKey{
			KeyID:        "key-svc-optional",
			KeyPrefix:    "tlge-live-svcn",
			ServiceID:    "batch-svc",
			TenantID:     "",
			IsActive:     true,
			Status:       entity.StatusActive,
			Scopes:       []string{"*"},
			RateLimitRPM: 1000,
		}

		tenantKey := "tlge-live-tenantfixed1234567890"
		repo.keys[mustHashKey(t, tenantKey)] = &entity.APIKey{
			KeyID:        "key-tenant-fixed",
			KeyPrefix:    "tlge-live-tenf",
			ServiceID:    "ext-svc",
			TenantID:     "tenant-fixed-01",
			IsActive:     true,
			Status:       entity.StatusActive,
			Scopes:       []string{"*"},
			RateLimitRPM: 1000,
		}

		// 1. /master で X-Tenant-ID 未指定 -> 200 OK、X-Tenant-ID ヘッダーは送られず X-Service-ID / X-User-Id は転送
		receivedHeaders = nil
		req := httptest.NewRequest(http.MethodGet, "/master/items", nil)
		req.Header.Set("Authorization", "Bearer "+svcKey)
		req.Header.Set("X-User-Id", "internal-user-1")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d (%s)", rec.Code, rec.Body.String())
		}
		if got := receivedHeaders.Values("X-Tenant-ID"); len(got) != 0 {
			t.Errorf("expected no X-Tenant-ID header when omitted, got %v", got)
		}
		if got := receivedHeaders.Get("X-Service-Id"); got != "batch-svc" {
			t.Errorf("expected X-Service-Id batch-svc, got %q", got)
		}
		if got := receivedHeaders.Get("X-User-Id"); got != "internal-user-1" {
			t.Errorf("expected X-User-Id forwarded, got %q", got)
		}

		// 2. /master で X-Tenant-ID を明示指定した場合は透過転送
		receivedHeaders = nil
		reqWithTenant := httptest.NewRequest(http.MethodGet, "/master/items", nil)
		reqWithTenant.Header.Set("Authorization", "Bearer "+svcKey)
		reqWithTenant.Header.Set("X-Tenant-ID", "tenant-optional-99")
		recWithTenant := httptest.NewRecorder()
		proxy.ServeHTTP(recWithTenant, reqWithTenant)
		if recWithTenant.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d", recWithTenant.Code)
		}
		if got := receivedHeaders.Get("X-Tenant-Id"); got != "tenant-optional-99" {
			t.Errorf("expected X-Tenant-Id tenant-optional-99, got %q", got)
		}

		// 3. /strict（未指定=グローバル true）は X-Tenant-ID 未指定だと 400 Bad Request
		reqStrict := httptest.NewRequest(http.MethodGet, "/strict/items", nil)
		reqStrict.Header.Set("Authorization", "Bearer "+svcKey)
		recStrict := httptest.NewRecorder()
		proxy.ServeHTTP(recStrict, reqStrict)
		if recStrict.Code != http.StatusBadRequest {
			t.Errorf("expected 400 Bad Request on strict route, got %d", recStrict.Code)
		}

		// 4. テナントキーは require_tenant_id=false ルートでも厳格境界を維持 (不一致 403 / 未指定はキー固定値注入)
		reqTenantConflict := httptest.NewRequest(http.MethodGet, "/master/items", nil)
		reqTenantConflict.Header.Set("Authorization", "Bearer "+tenantKey)
		reqTenantConflict.Header.Set("X-Tenant-ID", "forged-tenant")
		recTenantConflict := httptest.NewRecorder()
		proxy.ServeHTTP(recTenantConflict, reqTenantConflict)
		if recTenantConflict.Code != http.StatusForbidden {
			t.Errorf("expected 403 Forbidden on tenant key conflict even on require_tenant_id=false route, got %d", recTenantConflict.Code)
		}

		receivedHeaders = nil
		reqTenantValid := httptest.NewRequest(http.MethodGet, "/master/items", nil)
		reqTenantValid.Header.Set("Authorization", "Bearer "+tenantKey)
		recTenantValid := httptest.NewRecorder()
		proxy.ServeHTTP(recTenantValid, reqTenantValid)
		if recTenantValid.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for tenant key, got %d", recTenantValid.Code)
		}
		if got := receivedHeaders.Get("X-Tenant-Id"); got != "tenant-fixed-01" {
			t.Errorf("expected X-Tenant-Id tenant-fixed-01, got %q", got)
		}
	})

	t.Run("global WithDefaultRequireTenantID(false) with per-route true override", func(t *testing.T) {
		repo := &mockKeyRepo{keys: make(map[string]*entity.APIKey)}
		limiter := ratelimit.NewInMemoryRateLimiter(time.Minute)
		t.Cleanup(limiter.Stop)
		vUsecase := usecase.NewVerifyUsecase(repo, limiter, testHashSecret)

		svcKey := "tlge-live-svcglobalopt123456789"
		repo.keys[mustHashKey(t, svcKey)] = &entity.APIKey{
			KeyID:        "key-svc-global-opt",
			KeyPrefix:    "tlge-live-svcg",
			ServiceID:    "common-svc",
			IsActive:     true,
			Status:       entity.StatusActive,
			Scopes:       []string{"*"},
			RateLimitRPM: 1000,
		}

		routes := []*RouteConfig{
			{Prefix: "/common", Target: backend.URL, Scope: "*"},
			{Prefix: "/tenant-only", Target: backend.URL, Scope: "*", RequireTenantID: boolPtr(true)},
		}
		proxy, err := NewMultiTargetProxy(routes, "", vUsecase, WithDefaultRequireTenantID(false))
		if err != nil {
			t.Fatalf("NewMultiTargetProxy failed: %v", err)
		}

		reqCommon := httptest.NewRequest(http.MethodGet, "/common/ping", nil)
		reqCommon.Header.Set("Authorization", "Bearer "+svcKey)
		recCommon := httptest.NewRecorder()
		proxy.ServeHTTP(recCommon, reqCommon)
		if recCommon.Code != http.StatusOK {
			t.Errorf("expected 200 OK for /common with global false, got %d", recCommon.Code)
		}

		reqTenantOnly := httptest.NewRequest(http.MethodGet, "/tenant-only/data", nil)
		reqTenantOnly.Header.Set("Authorization", "Bearer "+svcKey)
		recTenantOnly := httptest.NewRecorder()
		proxy.ServeHTTP(recTenantOnly, reqTenantOnly)
		if recTenantOnly.Code != http.StatusBadRequest {
			t.Errorf("expected 400 Bad Request for /tenant-only override, got %d", recTenantOnly.Code)
		}
	})
}

func TestMultiTargetProxy_TransportPoolAndCustomUserContextHeaders(t *testing.T) {
	if gatewayTransport.MaxIdleConnsPerHost < 1024 {
		t.Errorf("expected gatewayTransport.MaxIdleConnsPerHost >= 1024, got %d", gatewayTransport.MaxIdleConnsPerHost)
	}
	if gatewayTransport.MaxIdleConns < 2048 {
		t.Errorf("expected gatewayTransport.MaxIdleConns >= 2048, got %d", gatewayTransport.MaxIdleConns)
	}

	t.Setenv("USER_CONTEXT_HEADERS", "X-Custom-User, X-Custom-Sig")

	var receivedHeaders http.Header
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backend.Close)

	routes := []*RouteConfig{
		{Prefix: "/api", Target: backend.URL, Scope: "api:*", StripPrefix: true},
	}
	proxy, repo := setupTestMultiProxy(t, routes, nil)

	if len(proxy.routes) == 0 || proxy.routes[0].proxy.BufferPool == nil {
		t.Fatalf("expected reverse proxy BufferPool to be configured")
	}

	tenantKey := "tlge-live-customhdr1234567890abcd"
	repo.keys[mustHashKey(t, tenantKey)] = &entity.APIKey{
		KeyID:        "key-custom-hdr",
		KeyPrefix:    "tlge-live-cust",
		TenantID:     "tenant-custom",
		ServiceID:    "svc-custom",
		Scopes:       []string{"api:*"},
		Status:       entity.StatusActive,
		IsActive:     true,
		RateLimitRPM: 1000,
	}

	req := httptest.NewRequest(http.MethodGet, "/api/check", nil)
	req.Header.Set("Authorization", "Bearer "+tenantKey)
	req.Header.Set("X-Custom-User", "spoofed-user")
	req.Header.Set("X-Custom-Sig", "spoofed-sig")
	req.Header.Set("X-Allowed-Header", "keep-me")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	if got := receivedHeaders.Get("X-Custom-User"); got != "" {
		t.Errorf("expected X-Custom-User to be stripped, got %q", got)
	}
	if got := receivedHeaders.Get("X-Custom-Sig"); got != "" {
		t.Errorf("expected X-Custom-Sig to be stripped, got %q", got)
	}
	if got := receivedHeaders.Get("X-Allowed-Header"); got != "keep-me" {
		t.Errorf("expected X-Allowed-Header to be preserved, got %q", got)
	}
}

