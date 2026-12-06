package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 0045 把 credit 精度由 6 位小数扩到 8 位：账本整数与 JSON 金额字段 ×100，numeric 列放宽但数值不变。
// 本测试在 0044 的结构上写入旧单位存量，再执行迁移，逐项断言换算结果与重建后的约束。
func TestCreditPrecision8Migration(t *testing.T) {
	baseURL := os.Getenv("TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("未设置 TEST_DATABASE_URL,跳过 credit 8 位精度迁移测试")
	}
	migrationsDir := os.Getenv("TEST_MIGRATIONS_DIR")
	if migrationsDir == "" {
		migrationsDir = "../../migrations"
	}
	const migration = "0045_credit_precision_8.sql"
	names, err := listMigrationFiles(migrationsDir)
	if err != nil {
		t.Fatal(err)
	}
	previousDir := t.TempDir()
	for _, name := range names {
		if name >= migration {
			continue
		}
		body, err := os.ReadFile(filepath.Join(migrationsDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(previousDir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, closeStore := newPostgresForTest(t, baseURL, previousDir)
	defer closeStore()
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	userID, teamID, orderID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("写入旧单位存量失败: %v\n%s", err, query)
		}
	}
	exec(`INSERT INTO users(id,email,password_hash,display_name,role) VALUES($1::uuid,'precision@test.local','x','u','user')`, userID)
	exec(`INSERT INTO teams(id,name,quota_credits,used_credits) VALUES($1::uuid,'precision',12.345678,1.5)`, teamID)
	exec(`INSERT INTO usage_records(request_id,user_id,team_id,model,upstream_model,credits_micro,status,price_snapshot)
		VALUES('precision-1',$1::uuid,$2::uuid,'m','m',1560,'ok','{"cost":{"estimatedMicro":1560},"sale":{"inputPerMtok":"3.000000"}}')`, userID, teamID)
	exec(`INSERT INTO payment_orders(id,out_trade_no,provider,configuration_id,target_type,target_id,team_id,user_id,app_id,seller_id,amount_fen,credit_micro,subject,created_at,expires_at,purchase_kind,package_snapshot)
		VALUES($1::uuid,'precision_order','alipay',$2::uuid,'team',$3::uuid,$3::uuid,$4::uuid,'a','s',2900,29000000,'s',$5,$6,'plan',
		'{"sku":"k","catalogRevision":"r","name":"n","targetType":"team","amountFen":2900,"creditMicro":29000000}')`,
		orderID, uuid.NewString(), teamID, userID, now, now.Add(time.Hour))
	exec(`INSERT INTO platform_config(key,value) VALUES
		('media:catalog:v1','{"models":[{"id":"m","priceMicro":1500000,"costMicro":900000,"tokenPriceMicroPerMillion":2000000,"flag":true,"note":"priceMicro"}]}'),
		('gateway:deepseek-web-tools:v1','{"searchSaleMicro":5000,"fetchSaleMicro":6000,"enabled":true}')
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`)

	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = RunMigrations(ctx, conn.Conn(), migrationsDir, nil)
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}

	queryText := func(query string, args ...any) string {
		t.Helper()
		var out string
		if err := s.pool.QueryRow(ctx, query, args...).Scan(&out); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
		return out
	}
	if got := queryText(`SELECT credits_micro::text FROM usage_records WHERE request_id='precision-1'`); got != "156000" {
		t.Fatalf("usage_records.credits_micro 应 ×100: %s", got)
	}
	if got := queryText(`SELECT price_snapshot::text FROM usage_records WHERE request_id='precision-1'`); got != `{"cost": {"estimatedMicro": 156000}, "sale": {"inputPerMtok": "3.000000"}}` {
		t.Fatalf("快照里的金额字段应 ×100 且单价字符串不变: %s", got)
	}
	if got := queryText(`SELECT credit_micro::text||'/'||(package_snapshot->>'creditMicro') FROM payment_orders WHERE id=$1::uuid`, orderID); got != "2900000000/2900000000" {
		t.Fatalf("订单与套餐快照金额必须同步换算: %s", got)
	}
	if got := queryText(`SELECT value::text FROM platform_config WHERE key='media:catalog:v1'`); got != `{"models": [{"id": "m", "flag": true, "note": "priceMicro", "costMicro": 90000000, "priceMicro": 150000000, "tokenPriceMicroPerMillion": 200000000}]}` {
		t.Fatalf("媒体目录金额字段应 ×100，文本值不得被改写: %s", got)
	}
	if got := queryText(`SELECT value::text FROM platform_config WHERE key='gateway:deepseek-web-tools:v1'`); got != `{"enabled": true, "fetchSaleMicro": 600000, "searchSaleMicro": 500000}` {
		t.Fatalf("DeepSeek 工具价应 ×100: %s", got)
	}
	// numeric 列只放宽小数位，数值保持不变。
	if got := queryText(`SELECT quota_credits::text||'/'||used_credits::text FROM teams WHERE id=$1::uuid`, teamID); got != "12.34567800/1.50000000" {
		t.Fatalf("numeric(18,8) 不应改变额度数值: %s", got)
	}
	// 重建的约束按新单位生效：1 分 = 1_000_000 单位；旧单位值与超限金额必须被拒绝。
	for label, query := range map[string]string{
		"旧单位的订单金额": `UPDATE payment_orders SET credit_micro=29000000 WHERE id='` + orderID + `'`,
		"超限的订单分数":  `UPDATE payment_orders SET amount_fen=1000000000000, credit_micro=1000000000000000000 WHERE id='` + orderID + `'`,
	} {
		if _, err := s.pool.Exec(ctx, query); err == nil {
			t.Fatalf("%s 应被约束拒绝", label)
		}
	}
	// 迁移不得重复执行：platform_migrations 已记账，再次运行不会二次 ×100。
	conn, err = s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = RunMigrations(ctx, conn.Conn(), migrationsDir, nil)
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}
	if got := queryText(`SELECT credits_micro::text FROM usage_records WHERE request_id='precision-1'`); got != "156000" {
		t.Fatalf("重复执行迁移不得二次换算: %s", got)
	}
}
