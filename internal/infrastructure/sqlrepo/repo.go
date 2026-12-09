package sqlrepo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kanmon-hq/tollgate/internal/domain/entity"
	"github.com/kanmon-hq/tollgate/internal/domain/repository"
)

// SQLRepository は database/sql を使う SQLite 向け KeyRepository 実装。
type SQLRepository struct {
	db *sql.DB
}

var _ repository.KeyRepository = (*SQLRepository)(nil)

// selectFields は SELECT/RETURNING で使うカラム一覧
const selectFields = `
    pk, key_id, key_prefix, name, tenant_id, service_id, scopes,
    status, is_active, allow_self_rotate, rate_limit_rpm, monthly_quota,
    current_month, current_month_usage, expires_at, ttl_seconds, rotation_meta,
    last_used_at, created_at, updated_at`

// ─── 書き込みヘルパー ─────────────────────────────────────────────────────────

func marshalScopes(scopes []string) string {
	b, _ := json.Marshal(scopes)
	if b == nil {
		return "[]"
	}
	return string(b)
}

func marshalRotationMeta(rm *entity.RotationMeta) sql.NullString {
	if rm == nil {
		return sql.NullString{}
	}
	b, _ := json.Marshal(rm)
	return sql.NullString{String: string(b), Valid: true}
}

func marshalLastUsedAt(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: t.UTC().Format(time.RFC3339), Valid: true}
}

func marshalExpiresAt(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ─── 読み取りヘルパー ─────────────────────────────────────────────────────────

type scanner interface {
	Scan(dest ...interface{}) error
}

func scanKey(row scanner) (*entity.APIKey, error) {
	var (
		pk, keyID, keyPrefix, name, tenantID, serviceID string
		scopesJSON, status                               string
		isActiveInt, allowSelfRotateInt                  int64
		rateLimitRPM                                     int
		monthlyQuota, currentMonthUsage, ttlSeconds      int64
		currentMonth                                     string
		expiresAt                                        sql.NullInt64
		rotationMetaJSON                                 sql.NullString
		lastUsedAt                                       sql.NullString
		createdAt, updatedAt                             string
	)

	if err := row.Scan(
		&pk, &keyID, &keyPrefix, &name, &tenantID, &serviceID,
		&scopesJSON, &status, &isActiveInt, &allowSelfRotateInt, &rateLimitRPM,
		&monthlyQuota, &currentMonth, &currentMonthUsage,
		&expiresAt, &ttlSeconds, &rotationMetaJSON, &lastUsedAt,
		&createdAt, &updatedAt,
	); err != nil {
		return nil, err
	}

	key := &entity.APIKey{
		PK:                pk,
		KeyID:             keyID,
		KeyPrefix:         keyPrefix,
		Name:              name,
		TenantID:          tenantID,
		ServiceID:         serviceID,
		Status:            entity.KeyStatus(status),
		IsActive:          isActiveInt != 0,
		AllowSelfRotate:   allowSelfRotateInt != 0,
		RateLimitRPM:      rateLimitRPM,
		MonthlyQuota:      monthlyQuota,
		CurrentMonthUsage: currentMonthUsage,
		CurrentMonth:      currentMonth,
		TTLSeconds:        ttlSeconds,
		CreatedAt:         createdAt,
		UpdatedAt:         updatedAt,
	}

	_ = json.Unmarshal([]byte(scopesJSON), &key.Scopes)
	if key.Scopes == nil {
		key.Scopes = []string{}
	}
	if expiresAt.Valid {
		v := expiresAt.Int64
		key.ExpiresAt = &v
	}
	if rotationMetaJSON.Valid && rotationMetaJSON.String != "" {
		var rm entity.RotationMeta
		if err := json.Unmarshal([]byte(rotationMetaJSON.String), &rm); err == nil {
			key.Rotation = &rm
		}
	}
	if lastUsedAt.Valid && lastUsedAt.String != "" {
		t, err := time.Parse(time.RFC3339, lastUsedAt.String)
		if err == nil {
			key.LastUsedAt = &t
		}
	}

	return key, nil
}

// ─── KeyRepository 実装 ───────────────────────────────────────────────────────

func (r *SQLRepository) PutKey(ctx context.Context, key *entity.APIKey) error {
	q := `
		INSERT INTO api_keys (
			pk, key_id, key_prefix, name, tenant_id, service_id, scopes,
			status, is_active, allow_self_rotate, rate_limit_rpm, monthly_quota,
			current_month, current_month_usage, expires_at, ttl_seconds, rotation_meta,
			last_used_at, created_at, updated_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(pk) DO UPDATE SET
			key_id=excluded.key_id, key_prefix=excluded.key_prefix, name=excluded.name,
			tenant_id=excluded.tenant_id, service_id=excluded.service_id, scopes=excluded.scopes,
			status=excluded.status, is_active=excluded.is_active, allow_self_rotate=excluded.allow_self_rotate,
			rate_limit_rpm=excluded.rate_limit_rpm,
			monthly_quota=excluded.monthly_quota, current_month=excluded.current_month,
			current_month_usage=excluded.current_month_usage, expires_at=excluded.expires_at,
			ttl_seconds=excluded.ttl_seconds,
			rotation_meta=excluded.rotation_meta, last_used_at=excluded.last_used_at,
			created_at=excluded.created_at, updated_at=excluded.updated_at`

	_, err := r.db.ExecContext(ctx, q,
		key.PK, key.KeyID, key.KeyPrefix, key.Name, key.TenantID, key.ServiceID,
		marshalScopes(key.Scopes), string(key.Status), boolToInt(key.IsActive), boolToInt(key.AllowSelfRotate), key.RateLimitRPM,
		key.MonthlyQuota, key.CurrentMonth, key.CurrentMonthUsage,
		marshalExpiresAt(key.ExpiresAt), key.TTLSeconds, marshalRotationMeta(key.Rotation),
		marshalLastUsedAt(key.LastUsedAt), key.CreatedAt, key.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("sqlrepo PutKey: %w", err)
	}
	return nil
}

func (r *SQLRepository) GetKeyByHash(ctx context.Context, keyHash string) (*entity.APIKey, error) {
	pk := "KEY#" + keyHash
	q := `SELECT` + selectFields + ` FROM api_keys WHERE pk = ?`
	row := r.db.QueryRowContext(ctx, q, pk)
	key, err := scanKey(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sqlrepo GetKeyByHash: %w", err)
	}
	return key, nil
}

func (r *SQLRepository) GetKeyByID(ctx context.Context, keyID string) (*entity.APIKey, error) {
	q := `SELECT` + selectFields + ` FROM api_keys WHERE key_id = ? LIMIT 1`
	row := r.db.QueryRowContext(ctx, q, keyID)
	key, err := scanKey(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sqlrepo GetKeyByID: %w", err)
	}
	return key, nil
}

func (r *SQLRepository) ListKeys(ctx context.Context, params entity.ListKeysParams) (*entity.ListKeysResult, error) {
	limit := params.Limit
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}

	var conditions []string
	var args []interface{}

	if params.TenantID != "" {
		conditions = append(conditions, "tenant_id = ?")
		args = append(args, params.TenantID)
	}

	if params.ServiceID != "" {
		conditions = append(conditions, "service_id = ?")
		args = append(args, params.ServiceID)
	}

	if params.Cursor != "" {
		conditions = append(conditions, "created_at < ?")
		args = append(args, params.Cursor)
	}

	q := `SELECT ` + selectFields + ` FROM api_keys`
	if len(conditions) > 0 {
		q += " WHERE " + strings.Join(conditions, " AND ")
	}
	q += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit+1)

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlrepo ListKeys: %w", err)
	}
	defer rows.Close()

	var keys []*entity.APIKey
	for rows.Next() {
		key, err := scanKey(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlrepo ListKeys scan: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if keys == nil {
		keys = []*entity.APIKey{}
	}

	var nextCursor string
	if len(keys) > limit {
		nextCursor = keys[limit-1].CreatedAt
		keys = keys[:limit]
	}

	return &entity.ListKeysResult{
		Keys:       keys,
		NextCursor: nextCursor,
	}, nil
}

func (r *SQLRepository) ListKeysByTenant(ctx context.Context, tenantID string) ([]*entity.APIKey, error) {
	res, err := r.ListKeys(ctx, entity.ListKeysParams{TenantID: tenantID, Limit: 100})
	if err != nil {
		return nil, err
	}
	return res.Keys, nil
}

func (r *SQLRepository) UpdateKeyStatus(ctx context.Context, keyHash string, status entity.KeyStatus, isActive bool) error {
	pk := "KEY#" + keyHash
	now := time.Now().UTC().Format(time.RFC3339)
	q := `UPDATE api_keys SET status = ?, is_active = ?, updated_at = ? WHERE pk = ?`
	_, err := r.db.ExecContext(ctx, q, string(status), boolToInt(isActive), now, pk)
	if err != nil {
		return fmt.Errorf("sqlrepo UpdateKeyStatus: %w", err)
	}
	return nil
}

func (r *SQLRepository) UpdateKeySettings(ctx context.Context, keyHash string, input entity.UpdateKeyInput) (*entity.APIKey, error) {
	pk := "KEY#" + keyHash
	now := time.Now().UTC().Format(time.RFC3339)

	sets := []string{"updated_at = ?"}
	args := []interface{}{now}

	if input.Name != nil {
		sets = append(sets, "name = ?")
		args = append(args, *input.Name)
	}
	if input.Scopes != nil {
		sets = append(sets, "scopes = ?")
		args = append(args, marshalScopes(*input.Scopes))
	}
	if input.RateLimitRPM != nil {
		sets = append(sets, "rate_limit_rpm = ?")
		args = append(args, *input.RateLimitRPM)
	}
	if input.MonthlyQuota != nil {
		sets = append(sets, "monthly_quota = ?")
		args = append(args, *input.MonthlyQuota)
	}
	if input.AllowSelfRotate != nil {
		sets = append(sets, "allow_self_rotate = ?")
		args = append(args, boolToInt(*input.AllowSelfRotate))
	}
	if input.ExpiresAt != nil {
		sets = append(sets, "expires_at = ?")
		if *input.ExpiresAt > 0 {
			args = append(args, *input.ExpiresAt)
		} else {
			args = append(args, sql.NullInt64{})
		}
	}
	if input.TTLSeconds != nil {
		ttl := *input.TTLSeconds
		if ttl < 0 {
			ttl = 0
		}
		sets = append(sets, "ttl_seconds = ?")
		args = append(args, ttl)
	}
	args = append(args, pk)

	q := fmt.Sprintf("UPDATE api_keys SET %s WHERE pk = ?", strings.Join(sets, ", "))
	if _, err := r.db.ExecContext(ctx, q, args...); err != nil {
		return nil, fmt.Errorf("sqlrepo UpdateKeySettings: %w", err)
	}
	return r.GetKeyByHash(ctx, keyHash)
}

func (r *SQLRepository) RotateKey(ctx context.Context, params entity.RotateKeyParams) (*entity.APIKey, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("sqlrepo RotateKey begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	// 1. 旧キーを取得
	oldKey, err := scanKey(tx.QueryRowContext(ctx,
		`SELECT`+selectFields+` FROM api_keys WHERE pk = ?`,
		"KEY#"+params.OldKeyHash,
	))
	if err == sql.ErrNoRows || oldKey == nil {
		return nil, fmt.Errorf("old key not found")
	}
	if err != nil {
		return nil, fmt.Errorf("sqlrepo RotateKey get old: %w", err)
	}

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)

	// 2. 旧キーを rotating に更新
	rm := entity.RotationMeta{
		OldKeyHash:           params.OldKeyHash,
		GracePeriodExpiresAt: params.GracePeriodExpiresAt,
	}
	rmJSON, _ := json.Marshal(rm)
	q := `UPDATE api_keys SET status = ?, rotation_meta = ?, updated_at = ? WHERE pk = ?`
	if _, err := tx.ExecContext(ctx, q, string(entity.StatusRotating), string(rmJSON), nowStr, "KEY#"+params.OldKeyHash); err != nil {
		return nil, fmt.Errorf("sqlrepo RotateKey update old: %w", err)
	}

	// 3. 新キーを挿入
	newKey := *oldKey
	newKey.PK = "KEY#" + params.NewKeyHash
	if params.NewKeyID != "" {
		newKey.KeyID = params.NewKeyID
	}
	newKey.KeyPrefix = params.NewKeyPrefix
	newKey.Status = entity.StatusActive
	newKey.IsActive = true
	newKey.Rotation = nil
	newKey.CreatedAt = nowStr
	newKey.UpdatedAt = nowStr
	if params.UpdateExpires {
		newKey.ExpiresAt = params.NewExpiresAt
		newKey.TTLSeconds = params.NewTTLSeconds
	}

	insertQ := `
		INSERT INTO api_keys (
			pk, key_id, key_prefix, name, tenant_id, service_id, scopes,
			status, is_active, allow_self_rotate, rate_limit_rpm, monthly_quota,
			current_month, current_month_usage, expires_at, ttl_seconds, rotation_meta,
			last_used_at, created_at, updated_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(pk) DO UPDATE SET
			key_id=excluded.key_id, key_prefix=excluded.key_prefix, name=excluded.name,
			status=excluded.status, is_active=excluded.is_active, allow_self_rotate=excluded.allow_self_rotate,
			expires_at=excluded.expires_at, ttl_seconds=excluded.ttl_seconds,
			updated_at=excluded.updated_at`

	if _, err := tx.ExecContext(ctx, insertQ,
		newKey.PK, newKey.KeyID, newKey.KeyPrefix, newKey.Name, newKey.TenantID, newKey.ServiceID,
		marshalScopes(newKey.Scopes), string(newKey.Status), boolToInt(newKey.IsActive), boolToInt(newKey.AllowSelfRotate), newKey.RateLimitRPM,
		newKey.MonthlyQuota, newKey.CurrentMonth, newKey.CurrentMonthUsage,
		marshalExpiresAt(newKey.ExpiresAt), newKey.TTLSeconds, marshalRotationMeta(newKey.Rotation),
		marshalLastUsedAt(newKey.LastUsedAt), newKey.CreatedAt, newKey.UpdatedAt,
	); err != nil {
		return nil, fmt.Errorf("sqlrepo RotateKey insert new: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("sqlrepo RotateKey commit: %w", err)
	}
	return &newKey, nil
}

func (r *SQLRepository) DeleteKey(ctx context.Context, keyHash string) error {
	pk := "KEY#" + keyHash
	q := `DELETE FROM api_keys WHERE pk = ?`
	_, err := r.db.ExecContext(ctx, q, pk)
	if err != nil {
		return fmt.Errorf("sqlrepo DeleteKey: %w", err)
	}
	return nil
}

func (r *SQLRepository) IncrementMonthlyUsage(ctx context.Context, keyHash, currentMonth string, delta int64) (int64, error) {
	pk := "KEY#" + keyHash
	// 月が変わっていればカウントをリセット、同月なら加算 (1 クエリでアトミック)
	q := `
		UPDATE api_keys
		SET
			current_month_usage = CASE WHEN current_month = ? THEN current_month_usage + ? ELSE ? END,
			current_month = ?
		WHERE pk = ?`

	if _, err := r.db.ExecContext(ctx, q, currentMonth, delta, delta, currentMonth, pk); err != nil {
		return 0, fmt.Errorf("sqlrepo IncrementMonthlyUsage: %w", err)
	}

	var usage int64
	selQ := `SELECT current_month_usage FROM api_keys WHERE pk = ?`
	if err := r.db.QueryRowContext(ctx, selQ, pk).Scan(&usage); err != nil {
		return 0, fmt.Errorf("sqlrepo IncrementMonthlyUsage select: %w", err)
	}
	return usage, nil
}

func (r *SQLRepository) UpdateLastUsedAt(ctx context.Context, keyHash string, t time.Time) error {
	pk := "KEY#" + keyHash
	q := `UPDATE api_keys SET last_used_at = ? WHERE pk = ?`
	_, err := r.db.ExecContext(ctx, q, t.UTC().Format(time.RFC3339), pk)
	if err != nil {
		return fmt.Errorf("sqlrepo UpdateLastUsedAt: %w", err)
	}
	return nil
}

func (r *SQLRepository) Ping(ctx context.Context) error {
	return r.db.PingContext(ctx)
}

// Close はデータベース接続を閉じる。
func (r *SQLRepository) Close() error {
	if r.db != nil {
		return r.db.Close()
	}
	return nil
}

func (r *SQLRepository) GetStats(ctx context.Context, tenantID, serviceID string) (*entity.KeyStats, error) {
	q := `SELECT 
		COUNT(*),
		COUNT(CASE WHEN status = 'active' THEN 1 END),
		COALESCE(SUM(current_month_usage), 0),
		COUNT(CASE WHEN status = 'rotating' THEN 1 END)
	FROM api_keys`
	var conditions []string
	var args []any
	if tenantID != "" {
		conditions = append(conditions, "tenant_id = ?")
		args = append(args, tenantID)
	}
	if serviceID != "" {
		conditions = append(conditions, "service_id = ?")
		args = append(args, serviceID)
	}
	if len(conditions) > 0 {
		q += " WHERE " + strings.Join(conditions, " AND ")
	}

	stats := &entity.KeyStats{
		Services: make([]string, 0),
		Tenants:  make([]string, 0),
	}
	err := r.db.QueryRowContext(ctx, q, args...).Scan(
		&stats.TotalKeys,
		&stats.ActiveKeys,
		&stats.TotalMonthlyUsage,
		&stats.RotatingKeys,
	)
	if err != nil {
		return nil, fmt.Errorf("sqlrepo GetStats: %w", err)
	}

	// 登録済みサービス一覧
	sRows, err := r.db.QueryContext(ctx, "SELECT DISTINCT service_id FROM api_keys WHERE service_id != '' ORDER BY service_id")
	if err == nil {
		defer sRows.Close()
		for sRows.Next() {
			var s string
			if err := sRows.Scan(&s); err == nil {
				stats.Services = append(stats.Services, s)
			}
		}
	}

	// 登録済みテナント一覧
	tRows, err := r.db.QueryContext(ctx, "SELECT DISTINCT tenant_id FROM api_keys WHERE tenant_id != '' ORDER BY tenant_id")
	if err == nil {
		defer tRows.Close()
		for tRows.Next() {
			var t string
			if err := tRows.Scan(&t); err == nil {
				stats.Tenants = append(stats.Tenants, t)
			}
		}
	}

	return stats, nil
}

// RevokeKeysByTenantID はテナントに紐づくすべてのキーを一括失効する (冪等性保証)
func (r *SQLRepository) RevokeKeysByTenantID(ctx context.Context, tenantID string) (int, error) {
	if tenantID == "" {
		return 0, nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	query := `UPDATE api_keys 
		SET status = 'revoked', is_active = 0, updated_at = ? 
		WHERE tenant_id = ? AND (status != 'revoked' OR is_active = 1)`
	res, err := r.db.ExecContext(ctx, query, now, tenantID)
	if err != nil {
		return 0, fmt.Errorf("sqlrepo RevokeKeysByTenantID: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sqlrepo RevokeKeysByTenantID rows affected: %w", err)
	}
	return int(affected), nil
}


// ─── スキーマ自動作成 ─────────────────────────────────────────────────────────

const createTableSQL = `
CREATE TABLE IF NOT EXISTS api_keys (
    pk                  TEXT PRIMARY KEY,
    key_id              TEXT NOT NULL,
    key_prefix          TEXT NOT NULL DEFAULT '',
    name                TEXT NOT NULL DEFAULT '',
    tenant_id           TEXT NOT NULL DEFAULT '',
    service_id          TEXT NOT NULL DEFAULT '',
    scopes              TEXT NOT NULL DEFAULT '[]',
    status              TEXT NOT NULL DEFAULT 'active',
    is_active           INTEGER NOT NULL DEFAULT 1,
    allow_self_rotate   INTEGER NOT NULL DEFAULT 0,
    rate_limit_rpm      INTEGER NOT NULL DEFAULT 0,
    monthly_quota       BIGINT NOT NULL DEFAULT 0,
    current_month       TEXT NOT NULL DEFAULT '',
    current_month_usage BIGINT NOT NULL DEFAULT 0,
    expires_at          BIGINT,
    ttl_seconds         BIGINT NOT NULL DEFAULT 0,
    rotation_meta       TEXT,
    last_used_at        TEXT,
    created_at          TEXT NOT NULL DEFAULT '',
    updated_at          TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_api_keys_tenant_id ON api_keys(tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_api_keys_key_id    ON api_keys(key_id);
`

// AutoMigrate はテーブルとインデックスを冪等に作成する。
func AutoMigrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, createTableSQL); err != nil {
		return fmt.Errorf("sqlrepo AutoMigrate: %w", err)
	}
	if err := ensureColumnExists(ctx, db, "api_keys", "allow_self_rotate", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("sqlrepo AutoMigrate allow_self_rotate: %w", err)
	}
	if err := ensureColumnExists(ctx, db, "api_keys", "ttl_seconds", "BIGINT NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("sqlrepo AutoMigrate ttl_seconds: %w", err)
	}
	return nil
}

func ensureColumnExists(ctx context.Context, db *sql.DB, table, column, columnDef string) error {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dfltValue sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	_, err = db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, columnDef))
	return err
}
