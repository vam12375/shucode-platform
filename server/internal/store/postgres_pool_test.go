package store

import (
	"testing"
	"time"
)

func TestParsePostgresPoolConfigDefaultsAndOverrides(t *testing.T) {
	t.Setenv("DB_MAX_CONNS", "")
	t.Setenv("DB_MIN_CONNS", "")

	cfg, err := parsePostgresPoolConfig("postgres://user:pass@localhost:5432/db")
	if err != nil {
		t.Fatalf("parse default dsn: %v", err)
	}
	if cfg.MaxConns != defaultPostgresMaxConns || cfg.MinConns != defaultPostgresMinConns {
		t.Fatalf("unexpected pool defaults: max=%d min=%d", cfg.MaxConns, cfg.MinConns)
	}
	if cfg.ConnConfig.ConnectTimeout != defaultPostgresConnectTimeout {
		t.Fatalf("unexpected connect timeout: %v", cfg.ConnConfig.ConnectTimeout)
	}
	if cfg.MaxConnLifetimeJitter != defaultPostgresLifetimeJitter {
		t.Fatalf("unexpected lifetime jitter: %v", cfg.MaxConnLifetimeJitter)
	}
	if cfg.ConnConfig.RuntimeParams["lock_timeout"] != defaultPostgresLockTimeout ||
		cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] != defaultPostgresIdleInTxTimeout ||
		cfg.ConnConfig.RuntimeParams["statement_timeout"] != defaultPostgresStatementTimeout {
		t.Fatalf("unexpected runtime params: %+v", cfg.ConnConfig.RuntimeParams)
	}

	// DSN 显式指定 pool_max_conns / pool_min_conns / statement_timeout 时不能被默认值或环境变量覆盖。
	t.Setenv("DB_MAX_CONNS", "32")
	t.Setenv("DB_MIN_CONNS", "5")
	explicit, err := parsePostgresPoolConfig("postgres://user:pass@localhost:5432/db?pool_max_conns=40&pool_min_conns=4&statement_timeout=15s&pool_max_conn_lifetime_jitter=2m")
	if err != nil {
		t.Fatalf("parse explicit dsn: %v", err)
	}
	if explicit.MaxConns != 40 || explicit.MinConns != 4 {
		t.Fatalf("DSN pool params were overwritten: max=%d min=%d", explicit.MaxConns, explicit.MinConns)
	}
	if explicit.ConnConfig.RuntimeParams["statement_timeout"] != "15s" {
		t.Fatalf("DSN statement_timeout was overwritten: %q", explicit.ConnConfig.RuntimeParams["statement_timeout"])
	}
	if explicit.MaxConnLifetimeJitter != 2*time.Minute {
		t.Fatalf("DSN jitter was overwritten: %v", explicit.MaxConnLifetimeJitter)
	}

	// DSN 未指定时生效环境变量，且 MinConns 不超过 MaxConns。
	t.Setenv("DB_MAX_CONNS", "3")
	t.Setenv("DB_MIN_CONNS", "10")
	fromEnv, err := parsePostgresPoolConfig("postgres://user:pass@localhost:5432/db")
	if err != nil {
		t.Fatalf("parse env dsn: %v", err)
	}
	if fromEnv.MaxConns != 3 || fromEnv.MinConns != 3 {
		t.Fatalf("unexpected env pool config: max=%d min=%d", fromEnv.MaxConns, fromEnv.MinConns)
	}
}
