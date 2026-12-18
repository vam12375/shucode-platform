package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RunMigrations 按文件名顺序执行并记账。彼此依赖的表切换必须一次提交，
// 否则后续校验失败会让上一版本遇到只有部分新表生效的数据库。
func RunMigrations(ctx context.Context, conn *pgx.Conn, migrationsDir string, log func(string)) error {
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS platform_migrations (
		name text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("建账表失败: %w", err)
	}
	names, err := listMigrationFiles(migrationsDir)
	if err != nil {
		return err
	}
	// 通常只需一次查询。只有存在待执行文件才开启迁移事务并在加锁后复核，
	// 否则每次启动和 seed 都会为每个已生效的文件再写一轮锁事务。
	rows, err := conn.Query(ctx, `SELECT name FROM platform_migrations`)
	if err != nil {
		return err
	}
	appliedNames, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(appliedNames))
	for _, name := range appliedNames {
		known[name] = true
	}
	for len(names) > 0 {
		end := 1
		if names[0] == "0052_usage_hourly_rollup_shards.sql" {
			for end < len(names) && names[end] <= "0055_atomic_media_and_usage.sql" {
				end++
			}
		}
		group := names[:end]
		names = names[end:]
		pending := false
		for _, name := range group {
			if !known[name] {
				pending = true
				break
			}
		}
		if !pending {
			continue
		}
		var applied []string
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `LOCK TABLE platform_migrations IN SHARE ROW EXCLUSIVE MODE`); err != nil {
				return err
			}
			for _, name := range group {
				var exists bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM platform_migrations WHERE name=$1)`, name).Scan(&exists); err != nil {
					return err
				}
				if exists {
					continue
				}
				content, err := os.ReadFile(filepath.Join(migrationsDir, name))
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, string(content)); err != nil {
					return fmt.Errorf("执行 %s: %w", name, err)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO platform_migrations (name) VALUES ($1)`, name); err != nil {
					return err
				}
				applied = append(applied, name)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if log != nil {
			for _, name := range applied {
				log("applied migration: " + name)
			}
		}
	}
	return nil
}

func listMigrationFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取迁移目录 %s: %w", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		names = append(names, entry.Name())
	}
	// TS localeCompare 对纯 ASCII 数字前缀文件名与字节序一致。
	sort.Strings(names)
	return names, nil
}
