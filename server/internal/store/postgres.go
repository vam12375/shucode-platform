package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/vam12375/shucode-platform/server/internal/credits"
)

// Postgres 实现:pgx 移植自 packages/db/src/postgres.ts。
// SQL(尤其额度临界区的条件更新、同事务结算、熔断计数)逐条对齐 TS。
// 数值口径:numeric(18,6) 全部以字符串进出;uuid 与 timestamptz 显式 cast。

type PostgresStore struct {
	pool *pgxpool.Pool
}

const (
	defaultPostgresMaxConns         int32 = 25
	defaultPostgresMinConns         int32 = 2
	defaultPostgresConnectTimeout         = 5 * time.Second
	defaultPostgresLifetimeJitter         = 5 * time.Minute
	defaultPostgresLockTimeout            = "5s"
	defaultPostgresIdleInTxTimeout        = "30s"
	defaultPostgresStatementTimeout       = "60s"
)

func parsePostgresPoolConfig(databaseURL string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	// 原实现在 ParseConfig 后硬编码 cfg.MaxConns=10 会覆盖 DSN 参数并在高并发/大盘查询下迅速打满池；
	// 优先尊重 DATABASE_URL 显式指定的 pool_max_conns / pool_min_conns，其次读取 DB_MAX_CONNS / DB_MIN_CONNS，
	// 未指定时使用合理默认值，并补充连接与锁/事务/语句超时保护。
	if !hasConnParam(databaseURL, "pool_max_conns") {
		if v, ok := parsePositiveInt32Env("DB_MAX_CONNS"); ok {
			cfg.MaxConns = v
		} else {
			cfg.MaxConns = defaultPostgresMaxConns
		}
	}
	if !hasConnParam(databaseURL, "pool_min_conns") {
		minConns := defaultPostgresMinConns
		if v, ok := parseNonNegativeInt32Env("DB_MIN_CONNS"); ok {
			minConns = v
		}
		if minConns > cfg.MaxConns {
			minConns = cfg.MaxConns
		}
		cfg.MinConns = minConns
	}
	if !hasConnParam(databaseURL, "pool_max_conn_lifetime_jitter") && cfg.MaxConnLifetimeJitter == 0 {
		cfg.MaxConnLifetimeJitter = defaultPostgresLifetimeJitter
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = defaultPostgresConnectTimeout
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	if _, ok := cfg.ConnConfig.RuntimeParams["lock_timeout"]; !ok {
		cfg.ConnConfig.RuntimeParams["lock_timeout"] = defaultPostgresLockTimeout
	}
	if _, ok := cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"]; !ok {
		cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = defaultPostgresIdleInTxTimeout
	}
	if _, ok := cfg.ConnConfig.RuntimeParams["statement_timeout"]; !ok {
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = defaultPostgresStatementTimeout
	}
	return cfg, nil
}

func hasConnParam(databaseURL, key string) bool {
	trimmed := strings.TrimSpace(databaseURL)
	if strings.HasPrefix(trimmed, "postgres://") || strings.HasPrefix(trimmed, "postgresql://") {
		if parsed, err := url.Parse(trimmed); err == nil {
			if parsed.Query().Has(key) {
				return true
			}
		}
	}
	for _, field := range strings.Fields(trimmed) {
		k, _, ok := strings.Cut(field, "=")
		if ok && k == key {
			return true
		}
	}
	return false
}

func parsePositiveInt32Env(name string) (int32, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || n <= 0 {
		return 0, false
	}
	return int32(n), true
}

func parseNonNegativeInt32Env(name string) (int32, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || n < 0 {
		return 0, false
	}
	return int32(n), true
}

func NewPostgres(ctx context.Context, databaseURL string) (*PostgresStore, error) {
	cfg, err := parsePostgresPoolConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &PostgresStore{pool: pool}, nil
}

func (s *PostgresStore) Dispose(context.Context) error {
	s.pool.Close()
	return nil
}

// uniqueViolation 判断 Postgres 唯一约束冲突(23505)。
func uniqueViolation(err error) bool {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState() == "23505"
	}
	return false
}

func queryErrNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// 用户写操作违反约束时翻译为端口语义错误；root 唯一索引与普通邮箱唯一索引必须区分。
func translateCreateUserError(err error, email string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == "23505" && pgErr.ConstraintName == "users_single_root":
			return ErrRootUserExists
		case pgErr.Code == "23505":
			return fmt.Errorf("%w: %s", ErrEmailTaken, strings.ToLower(strings.TrimSpace(email)))
		}
	}
	return err
}

func translateUpdateUserError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == "23505" && pgErr.ConstraintName == "users_single_root":
			return ErrRootUserExists
		case pgErr.Code == "23514" && pgErr.ConstraintName == "users_root_enabled":
			return ErrRootUserProtected
		}
	}
	return err
}

// ---- users ----

const userCols = `id::text, email, password_hash, display_name, role, disabled_at, created_at`

func scanUser(rows pgx.Rows) (*UserRecord, error) {
	var (
		u    UserRecord
		role string
	)
	if err := rows.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.DisplayName, &role, &u.DisabledAt, &u.CreatedAt); err != nil {
		return nil, err
	}
	u.Role = UserRole(role)
	return &u, nil
}

func (s *PostgresStore) FindUserByEmail(ctx context.Context, email string) (*UserRecord, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+userCols+` FROM users WHERE lower(email) = lower($1) LIMIT 1`, email)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanUser(rows)
}

func (s *PostgresStore) FindUserByID(ctx context.Context, id string) (*UserRecord, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+userCols+` FROM users WHERE id = $1::uuid LIMIT 1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanUser(rows)
}

func (s *PostgresStore) FindRootUser(ctx context.Context) (*UserRecord, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+userCols+` FROM users WHERE role = 'root' LIMIT 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanUser(rows)
}

func (s *PostgresStore) CreateUser(ctx context.Context, input UserInput) (*UserRecord, error) {
	rows, err := s.pool.Query(ctx, `
		INSERT INTO users (email, password_hash, display_name, role)
		VALUES (lower(trim($1)), $2, $3, $4)
		RETURNING `+userCols,
		input.Email, input.PasswordHash, input.DisplayName, string(input.Role))
	if err != nil {
		return nil, translateCreateUserError(err, input.Email)
	}
	defer rows.Close()
	if !rows.Next() {
		// pgx 把唯一约束错误延迟到 rows.Err(),必须在 Next() 之后翻译。
		if err := rows.Err(); err != nil {
			return nil, translateCreateUserError(err, input.Email)
		}
		return nil, nil
	}
	return scanUser(rows)
}

func (s *PostgresStore) ListUsers(ctx context.Context) ([]UserRecord, error) {
	// 列表接口不读取 password_hash，避免冗余传输敏感凭证。
	rows, err := s.pool.Query(ctx, `SELECT id::text, email, '', display_name, role, disabled_at, created_at FROM users ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserRecord{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateUser(ctx context.Context, id string, patch UpdateUserPatch) (*UserRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	disabling := patch.HasDisabled && patch.DisabledAt != nil
	var lockedTeamIDs []string
	if disabling {
		// 团队锁必须先于用户锁，与成员写入保持同序；遗留多团队数据按 ID 顺序锁定。
		// 否则并发停用两位管理员会各自读到另一人可用，或与成员移除形成死锁。
		rows, err := tx.Query(ctx, `SELECT t.id::text FROM teams t WHERE EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=t.id AND m.user_id=$1::uuid) ORDER BY t.id FOR UPDATE`, id)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var teamID string
			if err := rows.Scan(&teamID); err != nil {
				rows.Close()
				return nil, err
			}
			lockedTeamIDs = append(lockedTeamIDs, teamID)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// 行锁把「判定 root 保护 → 写入」串行化；root 唯一/不可禁用再由 DB 约束兜底。
	var currentRole string
	if err := tx.QueryRow(ctx,
		`SELECT role FROM users WHERE id = $1::uuid FOR UPDATE`, id).Scan(&currentRole); err != nil {
		if queryErrNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	effectiveRole := currentRole
	if patch.Role != nil {
		effectiveRole = string(*patch.Role)
	}
	if currentRole == string(RoleRoot) &&
		((patch.Role != nil && *patch.Role != RoleRoot) || disabling) {
		return nil, ErrRootUserProtected
	}
	if effectiveRole == string(RoleRoot) && currentRole != string(RoleRoot) {
		var otherRoot bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM users WHERE role = 'root' AND id <> $1::uuid)`, id).Scan(&otherRoot); err != nil {
			return nil, err
		}
		if otherRoot {
			return nil, ErrRootUserExists
		}
	}
	if effectiveRole == string(RoleRoot) && disabling {
		return nil, ErrRootUserProtected
	}

	if disabling {
		for _, teamID := range lockedTeamIDs {
			if err := protectTeamAdmin(ctx, tx, teamID, id); err != nil {
				return nil, err
			}
		}
	}

	rows, err := tx.Query(ctx, `
		UPDATE users SET
			display_name = COALESCE($2, display_name),
			password_hash = COALESCE($3, password_hash),
			role = COALESCE($4, role),
			disabled_at = CASE WHEN $5::boolean THEN $6::timestamptz ELSE disabled_at END
		WHERE id = $1::uuid
		RETURNING `+userCols,
		id, patch.DisplayName, patch.PasswordHash, nullableRole(patch.Role),
		patch.HasDisabled, nullableTime(patch.DisabledAt))
	if err != nil {
		return nil, translateUpdateUserError(err)
	}
	if !rows.Next() {
		err := rows.Err()
		rows.Close()
		if err != nil {
			return nil, translateUpdateUserError(err)
		}
		return nil, nil
	}
	user, err := scanUser(rows)
	rows.Close()
	if err != nil {
		return nil, translateUpdateUserError(err)
	}
	if disabling || patch.RevokeAPIKeys {
		if err := revokeAPIKeysForUserExec(ctx, tx, id, time.Now()); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return user, nil
}

// ---- sessions ----

func (s *PostgresStore) CreateSession(ctx context.Context, record SessionRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sessions (token_hash, user_id, created_at, expires_at, last_seen_at, security_version)
		VALUES ($1, $2::uuid, $3::timestamptz, $4::timestamptz, $5::timestamptz, $6)`,
		record.TokenHash, record.UserID, record.CreatedAt, record.ExpiresAt, record.LastSeenAt, record.SecurityVersion)
	return err
}

func (s *PostgresStore) FindSession(ctx context.Context, tokenHash string) (*SessionRecord, error) {
	var r SessionRecord
	err := s.pool.QueryRow(ctx, `
		SELECT token_hash, user_id::text, created_at, expires_at, last_seen_at, security_version
		FROM sessions WHERE token_hash = $1 LIMIT 1`, tokenHash).
		Scan(&r.TokenHash, &r.UserID, &r.CreatedAt, &r.ExpiresAt, &r.LastSeenAt, &r.SecurityVersion)
	if err != nil {
		if queryErrNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	return &r, nil
}

// touchThrottleWindow 是设备与个人密钥 last_used_at 的写入节流窗口。
const touchThrottleWindow = 60 * time.Second

func (s *PostgresStore) TouchSession(ctx context.Context, tokenHash string, at time.Time) error {
	// 按时间单调更新，防止较早开始的请求覆盖更新的会话活动时间。
	_, err := s.pool.Exec(ctx, `
		UPDATE sessions SET last_seen_at = $2::timestamptz
		WHERE token_hash = $1 AND last_seen_at < $2::timestamptz`, tokenHash, at)
	return err
}

func (s *PostgresStore) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

func (s *PostgresStore) DeleteSessionsForUser(ctx context.Context, userID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1::uuid`, userID)
	return err
}

// ---- teams ----

const teamCols = `id::text, name, quota_credits::text, used_credits::text, reserved_credits::text, unlimited,
	rpm_limit, tpm_limit, concurrency_limit, created_at, disabled_at`

func scanTeamTeamRow(rows pgx.Rows) (*TeamRecord, error) {
	var (
		t                TeamRecord
		quota, used, res *string
	)
	if err := rows.Scan(&t.ID, &t.Name, &quota, &used, &res, &t.Unlimited,
		&t.RPMLimit, &t.TPMLimit, &t.ConcurrencyLimit, &t.CreatedAt, &t.DisabledAt); err != nil {
		return nil, err
	}
	t.QuotaCredits, t.UsedCredits, t.ReservedCredits = derefString2(quota), derefString2(used), derefString2(res)
	return &t, nil
}

// numeric 列以二进制协议读到 *string;非空保证下用指针承接。
func derefString2(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *PostgresStore) CreateTeam(ctx context.Context, input CreateTeamInput) (*TeamRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		INSERT INTO teams (name, quota_credits, unlimited)
		VALUES (trim($1), $2::numeric, $3)
		RETURNING `+teamCols, input.Name, input.QuotaCredits, input.Unlimited)
	if err != nil {
		if uniqueViolation(err) {
			return nil, fmt.Errorf("%w: %s", ErrTeamNameTaken, strings.TrimSpace(input.Name))
		}
		return nil, err
	}
	if !rows.Next() {
		rows.Close()
		if err := rows.Err(); err != nil {
			if uniqueViolation(err) {
				return nil, fmt.Errorf("%w: %s", ErrTeamNameTaken, strings.TrimSpace(input.Name))
			}
			return nil, err
		}
		return nil, nil
	}
	team, err := scanTeamTeamRow(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	if micro, parseErr := credits.ParseCreditsToMicro(team.QuotaCredits); parseErr != nil {
		return nil, ErrInvalidInput
	} else if micro > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO team_quota_adjustments (team_id, action, old_quota_credits, new_quota_credits, old_unlimited, new_unlimited, created_at) VALUES ($1::uuid, 'initial_grant', 0, $2::numeric, false, $3, $4)`, team.ID, team.QuotaCredits, team.Unlimited, team.CreatedAt); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return team, nil
}

func (s *PostgresStore) GetTeam(ctx context.Context, id string) (*TeamRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+teamCols+` FROM teams WHERE id = $1::uuid LIMIT 1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanTeamTeamRow(rows)
}

func (s *PostgresStore) ListTeams(ctx context.Context) ([]TeamWithUsage, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id::text, t.name, t.quota_credits::text, t.used_credits::text, t.reserved_credits::text, t.unlimited,
			t.rpm_limit, t.tpm_limit, t.concurrency_limit, t.created_at, t.disabled_at,
			(SELECT count(*)::int FROM team_members m WHERE m.team_id = t.id) AS member_count
		FROM teams t
		WHERE NOT EXISTS (SELECT 1 FROM personal_accounts p WHERE p.team_id=t.id)
		ORDER BY t.created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TeamWithUsage{}
	for rows.Next() {
		var (
			team        TeamRecord
			quota       *string
			used        *string
			reserved    *string
			memberCount int64
		)
		if err := rows.Scan(&team.ID, &team.Name, &quota, &used, &reserved, &team.Unlimited,
			&team.RPMLimit, &team.TPMLimit, &team.ConcurrencyLimit, &team.CreatedAt, &team.DisabledAt, &memberCount); err != nil {
			return nil, err
		}
		team.QuotaCredits, team.UsedCredits, team.ReservedCredits = derefString2(quota), derefString2(used), derefString2(reserved)
		out = append(out, TeamWithUsage{Team: team, MemberCount: memberCount})
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateTeam(ctx context.Context, id string, patch UpdateTeamPatch) (*TeamRecord, error) {
	if patch.QuotaIncreaseMicro != nil {
		return nil, ErrInvalidInput
	}
	// 启停与素材操作的 KEY SHARE 必须互斥。单纯 UPDATE 非键字段只拿
	// NO KEY UPDATE，可能在校验成员之后、素材提交之前完成停用。
	if patch.HasDisabled && patch.QuotaCredits == nil {
		return s.UpdateTeamWithAccounting(ctx, id, patch, "", nil)
	}
	if patch.QuotaCredits == nil {
		rows, err := s.pool.Query(ctx, `
		UPDATE teams SET
			name = COALESCE($2, name),
			quota_credits = COALESCE($3::numeric, quota_credits),
			unlimited = COALESCE($4::boolean, unlimited),
			rpm_limit = COALESCE($7::integer, rpm_limit),
			tpm_limit = COALESCE($8::integer, tpm_limit),
			concurrency_limit = COALESCE($9::integer, concurrency_limit),
			disabled_at = CASE WHEN $5::boolean THEN $6::timestamptz ELSE disabled_at END
		WHERE id = $1::uuid
		RETURNING `+teamCols,
			id, patch.Name, patch.QuotaCredits, patch.Unlimited, patch.HasDisabled, nullableTime(patch.DisabledAt),
			patch.RPMLimit, patch.TPMLimit, patch.ConcurrencyLimit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		if !rows.Next() {
			return nil, rows.Err()
		}
		return scanTeamTeamRow(rows)
	}
	return s.UpdateTeamWithAccounting(ctx, id, patch, "set_quota", nil)
}

// UpdateTeamWithAccounting:锁团队行 → 更新 → 额度流水/审计 → 提交。
// 旧额度从锁内读取，避免“先查旧值、再更新”之间的并发覆盖。
func (s *PostgresStore) UpdateTeamWithAccounting(ctx context.Context, id string, patch UpdateTeamPatch, adjustmentAction string, audit *InsertAuditLogInput) (*TeamRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var oldQuota string
	var oldUnlimited bool
	err = tx.QueryRow(ctx, `SELECT quota_credits::text, unlimited FROM teams WHERE id = $1::uuid FOR UPDATE`, id).
		Scan(&oldQuota, &oldUnlimited)
	if queryErrNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if patch.QuotaIncreaseMicro != nil && audit != nil && audit.EventID != "" {
		// 金额累加和事件去重都在同一团队锁内，网络重试不能重复到账。
		var duplicate bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM admin_audit_logs WHERE event_id=$1)`, audit.EventID).Scan(&duplicate); err != nil {
			return nil, err
		}
		if duplicate {
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return s.GetTeam(ctx, id)
		}
	}
	patch, err = prepareTeamCreditIncrease(oldQuota, patch, audit)
	if err != nil {
		return nil, err
	}
	if patch.QuotaCredits != nil && adjustmentAction == "" {
		adjustmentAction = "set_quota"
	}
	rows, err := tx.Query(ctx, `
		UPDATE teams SET
			name = COALESCE($2, name),
			quota_credits = COALESCE($3::numeric, quota_credits),
			unlimited = COALESCE($4::boolean, unlimited),
			rpm_limit = COALESCE($7::integer, rpm_limit),
			tpm_limit = COALESCE($8::integer, tpm_limit),
			concurrency_limit = COALESCE($9::integer, concurrency_limit),
			disabled_at = CASE WHEN $5::boolean THEN $6::timestamptz ELSE disabled_at END
		WHERE id = $1::uuid
		RETURNING `+teamCols,
		id, patch.Name, patch.QuotaCredits, patch.Unlimited, patch.HasDisabled, nullableTime(patch.DisabledAt),
		patch.RPMLimit, patch.TPMLimit, patch.ConcurrencyLimit)
	if err != nil {
		return nil, err
	}
	if !rows.Next() {
		rows.Close()
		return nil, rows.Err()
	}
	team, err := scanTeamTeamRow(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	if adjustmentAction != "" && (team.QuotaCredits != oldQuota || team.Unlimited != oldUnlimited) {
		if _, err := tx.Exec(ctx, `
			INSERT INTO team_quota_adjustments (
				team_id, actor_user_id, action,
				old_quota_credits, new_quota_credits, old_unlimited, new_unlimited
			) VALUES ($1::uuid, $2::uuid, $3, $4::numeric, $5::numeric, $6, $7)`,
			id, emptyToNil(auditActorID(audit)), adjustmentAction,
			oldQuota, team.QuotaCredits, oldUnlimited, team.Unlimited); err != nil {
			return nil, err
		}
	}
	if audit != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO admin_audit_logs (event_id, actor_user_id, action, target_type, target_id, detail, team_id)
			VALUES (NULLIF($7, ''), $1::uuid, $2, $3, $4, $5, $6::uuid)
			ON CONFLICT DO NOTHING`,
			emptyToNil(audit.ActorUserID), audit.Action, emptyToNil(audit.TargetType), emptyToNil(audit.TargetID),
			nullableBytes(audit.Detail), nullIfEmpty(audit.TeamID), audit.EventID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return team, nil
}

func auditActorID(entry *InsertAuditLogInput) string {
	if entry == nil {
		return ""
	}
	return entry.ActorUserID
}

func (s *PostgresStore) ListMembers(ctx context.Context, teamID string) ([]TeamMemberView, error) {
	// 成员列表不读取 u.password_hash。
	rows, err := s.pool.Query(ctx, `
		SELECT m.role, m.created_at, m.disabled_at, COALESCE(m.monthly_budget_credits::text, ''),
			u.id::text, u.email, u.display_name, u.role, u.disabled_at, u.created_at
		FROM team_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.team_id = $1::uuid
		ORDER BY m.created_at ASC`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TeamMemberView{}
	for rows.Next() {
		var (
			v        TeamMemberView
			memRole  string
			userRole string
		)
		if err := rows.Scan(&memRole, &v.CreatedAt, &v.MemberDisabledAt, &v.MonthlyBudgetCredits, &v.User.ID, &v.User.Email, &v.User.DisplayName, &userRole, &v.User.DisabledAt, &v.User.CreatedAt); err != nil {
			return nil, err
		}
		v.User.Role = UserRole(userRole)
		v.Role = TeamMemberRole(memRole)
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListTeamsForUser(ctx context.Context, userID string) ([]TeamMembership, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.role AS member_role, m.disabled_at, COALESCE(m.monthly_budget_credits::text, ''),
			t.id::text, t.name, t.quota_credits::text, t.used_credits::text, t.reserved_credits::text, t.unlimited,
			t.rpm_limit, t.tpm_limit, t.concurrency_limit, t.created_at, t.disabled_at
		FROM team_members m
		JOIN teams t ON t.id = m.team_id
		WHERE m.user_id = $1::uuid
		ORDER BY m.created_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TeamMembership{}
	for rows.Next() {
		var (
			role           string
			memberDisabled *time.Time
			memberBudget   string
			member         TeamRecord
			quota          *string
			used           *string
			reserved       *string
		)
		if err := rows.Scan(&role, &memberDisabled, &memberBudget, &member.ID, &member.Name, &quota, &used, &reserved, &member.Unlimited,
			&member.RPMLimit, &member.TPMLimit, &member.ConcurrencyLimit, &member.CreatedAt, &member.DisabledAt); err != nil {
			return nil, err
		}
		member.QuotaCredits, member.UsedCredits, member.ReservedCredits = derefString2(quota), derefString2(used), derefString2(reserved)
		out = append(out, TeamMembership{Team: member, Role: TeamMemberRole(role), MemberDisabledAt: memberDisabled, MonthlyBudgetCredits: memberBudget})
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListAllMemberships(ctx context.Context) ([]AllMembershipRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.team_id::text, t.name, m.user_id::text, m.role,
			COALESCE(m.monthly_budget_credits::text, ''), m.disabled_at, m.created_at
		FROM team_members m
		JOIN teams t ON t.id = m.team_id
		ORDER BY m.created_at ASC, m.team_id ASC, m.user_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AllMembershipRow{}
	for rows.Next() {
		var (
			row  AllMembershipRow
			role string
		)
		if err := rows.Scan(&row.TeamID, &row.TeamName, &row.UserID, &role,
			&row.MonthlyBudgetCredits, &row.MemberDisabledAt, &row.JoinedAt); err != nil {
			return nil, err
		}
		row.Role = TeamMemberRole(role)
		out = append(out, row)
	}
	return out, rows.Err()
}

func nullableRole(r *UserRole) any {
	if r == nil {
		return nil
	}
	return string(*r)
}

func nullableTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}
