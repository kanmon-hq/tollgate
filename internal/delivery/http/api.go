package http

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/kanmon-hq/tollgate/internal/config"
	"github.com/kanmon-hq/tollgate/internal/domain/repository"
	"github.com/kanmon-hq/tollgate/internal/usecase"
)

func NewRouter(cfg *config.Config, keyUsecase *usecase.KeyUsecase, verifyUsecase *usecase.VerifyUsecase, repo repository.KeyRepository, proxyHandler http.Handler, healthState ...*HealthState) http.Handler {
	mux := http.NewServeMux()

	// 1. Huma v2 OpenAPI 3.1 設定
	humaConfig := huma.DefaultConfig("Tollgate", "1.0.0")
	humaConfig.DocsPath = cfg.DocsPath                // 未指定(空文字)の場合はドキュメント UI が無効化される
	humaConfig.DocsRenderer = huma.DocsRendererScalar // Stoplight Elements → Scalar に切り替え

	if cfg.OpenAPIPath != "" {
		humaConfig.OpenAPIPath = strings.TrimSuffix(cfg.OpenAPIPath, ".json")
	} else {
		humaConfig.OpenAPIPath = "" // 未指定(空文字)の場合は OpenAPI スキーマ提供が無効化される
	}
	humaConfig.Info.Description = "マルチテナント対応 API キー管理およびリクエストレートリミット / クォータ検証 Web API & リバースプロキシ"

	// Security Schemes 定義
	if humaConfig.Components == nil {
		humaConfig.Components = &huma.Components{}
	}
	if humaConfig.Components.SecuritySchemes == nil {
		humaConfig.Components.SecuritySchemes = map[string]*huma.SecurityScheme{}
	}
	humaConfig.Components.SecuritySchemes["adminBearerAuth"] = &huma.SecurityScheme{
		Type:        "http",
		Scheme:      "bearer",
		Description: "Admin API Key via Authorization: Bearer <ADMIN_API_KEY>",
	}
	humaConfig.Components.SecuritySchemes["apiKeyBearerAuth"] = &huma.SecurityScheme{
		Type:        "http",
		Scheme:      "bearer",
		Description: "Client API Key via Authorization: Bearer <API_KEY>",
	}

	api := humago.New(mux, humaConfig)

	// 2. Admin API 認証ミドルウェア (/v1/admin/ 配下の保護)
	api.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		path := ctx.URL().Path
		if strings.HasPrefix(path, "/v1/admin/") || path == "/v1/admin" {
			adminKeys := cfg.ValidAdminAPIKeys()
			if len(adminKeys) == 0 {
				_ = huma.WriteErr(api, ctx, http.StatusUnauthorized, "ADMIN_API_KEY is not configured on server", nil)
				return
			}

			authHeader := ctx.Header("Authorization")
			var providedKey string
			if strings.HasPrefix(authHeader, "Bearer ") {
				providedKey = strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			} else if adminSecret := strings.TrimSpace(ctx.Header("X-Admin-Secret")); adminSecret != "" {
				if strings.HasPrefix(adminSecret, "Bearer ") {
					adminSecret = strings.TrimSpace(strings.TrimPrefix(adminSecret, "Bearer "))
				}
				providedKey = adminSecret
			}

			if !matchAnyAdminKey(providedKey, adminKeys) {
				_ = huma.WriteErr(api, ctx, http.StatusUnauthorized, "invalid or missing admin api key", nil)
				return
			}
		}
		next(ctx)
	})

	// OpenAPI 3.1 JSON エンドポイント (OPENAPI_PATH が指定されている場合のみ提供)
	if cfg.OpenAPIPath != "" {
		mux.HandleFunc(cfg.OpenAPIPath, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.oai.openapi+json")
			enc := json.NewEncoder(w)
			enc.SetIndent("", "  ")
			_ = enc.Encode(api.OpenAPI())
		})
	}

	// 3. 各エンドポイントの登録
	RegisterHealthHandler(api, repo, healthState...)
	RegisterMetricsHandler(api)
	RegisterKeyHandlers(api, keyUsecase)
	RegisterVerifyHandler(api, verifyUsecase)
	RegisterScopeHandlers(api, cfg.Routes)

	// 4. リバースプロキシ (プロキシハンドラーが存在する場合)
	if proxyHandler != nil {
		// Huma / 管理系エンドポイント以外のすべてのリクエストをプロキシに流す
		mux.Handle("/", proxyHandler)
	}

	// 5. CORS ミドルウェア (CORS_ALLOWED_ORIGINS 未指定時は CORS ヘッダーを付与しない)
	return corsMiddleware(cfg.CORSAllowedOrigins, mux)
}

func matchAnyAdminKey(providedKey string, expectedKeys []string) bool {
	providedBytes := []byte(providedKey)
	matched := 0
	for _, expected := range expectedKeys {
		expectedBytes := []byte(expected)
		candidate := providedBytes
		lengthMatch := 1
		if len(candidate) != len(expectedBytes) {
			lengthMatch = 0
			candidate = expectedBytes // dummy comparison to ensure constant time per key
		}
		if subtle.ConstantTimeCompare(candidate, expectedBytes) == 1 && lengthMatch == 1 {
			matched = 1
		}
	}
	return matched == 1
}

func setCORSHeaders(w http.ResponseWriter, origin string) {
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Admin-Secret, X-Tenant-ID, X-Service-ID, X-User-ID")
	w.Header().Set("Access-Control-Max-Age", "86400")
}

func corsMiddleware(allowedOrigins []string, next http.Handler) http.Handler {
	if len(allowedOrigins) == 0 {
		return next
	}

	allowAll := slices.Contains(allowedOrigins, "*")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if allowAll {
			setCORSHeaders(w, "*")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		allowed := origin != "" && slices.Contains(allowedOrigins, origin)
		isPreflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""

		if allowed {
			setCORSHeaders(w, origin)
			if isPreflight {
				w.Header().Add("Vary", "Access-Control-Request-Method")
				w.Header().Add("Vary", "Access-Control-Request-Headers")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		} else if isPreflight {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r)
	})
}
