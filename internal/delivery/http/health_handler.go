package http

import (
	"context"
	"log"
	"net/http"
	"sync/atomic"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kanmon-hq/tollgate/internal/domain/repository"
)

// HealthState は Graceful Shutdown 移行状態などヘルスプローブの共有状態を保持する。
type HealthState struct {
	shuttingDown atomic.Bool
}

// NewHealthState は新しい HealthState を生成する。
func NewHealthState() *HealthState {
	return &HealthState{}
}

// SetShuttingDown はシャットダウン移行フラグを更新する。true で /readyz・/healthz が 503 を返す。
func (s *HealthState) SetShuttingDown(val bool) {
	if s != nil {
		s.shuttingDown.Store(val)
	}
}

// IsShuttingDown はシャットダウン移行中かどうかを返す。
func (s *HealthState) IsShuttingDown() bool {
	return s != nil && s.shuttingDown.Load()
}

type HealthOutput struct {
	Body struct {
		Status   string `json:"status" example:"ok" doc:"稼働ステータス"`
		Service  string `json:"service" example:"tollgate" doc:"サービス名"`
		Database string `json:"database,omitempty" example:"connected" doc:"DynamoDB 疎通ステータス"`
	}
}

func RegisterHealthHandler(api huma.API, repo repository.KeyRepository, state ...*HealthState) {
	var healthState *HealthState
	if len(state) > 0 {
		healthState = state[0]
	}

	healthHandler := func(ctx context.Context, input *struct{}) (*HealthOutput, error) {
		resp := &HealthOutput{}
		resp.Body.Status = "ok"
		resp.Body.Service = "tollgate"

		if healthState.IsShuttingDown() {
			resp.Body.Status = "terminating"
			return resp, huma.Error503ServiceUnavailable("server is gracefully shutting down")
		}

		if err := repo.Ping(ctx); err != nil {
			resp.Body.Status = "degraded"
			resp.Body.Database = "disconnected"
			log.Printf("[ERROR] %s: %v", "DynamoDB 疎通不可", err)
			return resp, huma.Error503ServiceUnavailable("DynamoDB 疎通不可")
		}
		resp.Body.Database = "connected"
		return resp, nil
	}

	// 1. GET /healthz (総合ヘルスチェック)
	huma.Register(api, huma.Operation{
		OperationID: "healthCheck",
		Method:      http.MethodGet,
		Path:        "/healthz",
		Summary:     "総合ヘルスチェック",
		Description: "プロセスの生存およびストレージへの疎通状態を総合的に確認します。",
		Tags:        []string{"System"},
	}, healthHandler)

	liveHandler := func(ctx context.Context, input *struct{}) (*HealthOutput, error) {
		resp := &HealthOutput{}
		resp.Body.Status = "alive"
		resp.Body.Service = "tollgate"
		return resp, nil
	}

	readyHandler := func(ctx context.Context, input *struct{}) (*HealthOutput, error) {
		resp := &HealthOutput{}
		resp.Body.Service = "tollgate"

		if healthState.IsShuttingDown() {
			resp.Body.Status = "terminating"
			return resp, huma.Error503ServiceUnavailable("server is gracefully shutting down")
		}

		if err := repo.Ping(ctx); err != nil {
			resp.Body.Status = "not_ready"
			resp.Body.Database = "disconnected"
			log.Printf("[ERROR] %s: %v", "DynamoDB 未接続", err)
			return resp, huma.Error503ServiceUnavailable("DynamoDB 未接続")
		}
		resp.Body.Status = "ready"
		resp.Body.Database = "connected"
		return resp, nil
	}

	// 2. Liveness プローブ (/livez)
	huma.Register(api, huma.Operation{
		OperationID: "livenessCheck",
		Method:      http.MethodGet,
		Path:        "/livez",
		Summary:     "Liveness プローブ (プロセスの死活監視)",
		Description: "コンテナ・プロセスの生存を確認します。外部依存関係を見ずに即座に 200 を返却します。",
		Tags:        []string{"System"},
	}, liveHandler)

	// 3. Readiness プローブ (/readyz)
	huma.Register(api, huma.Operation{
		OperationID: "readinessCheck",
		Method:      http.MethodGet,
		Path:        "/readyz",
		Summary:     "Readiness プローブ (トラフィック受付準備監視)",
		Description: "ストレージへの接続が完了し、トラフィックを受け入れ可能か確認します。DB 疎通不可時またはシャットダウン移行時は 503 を返却します。",
		Tags:        []string{"System"},
	}, readyHandler)
}
