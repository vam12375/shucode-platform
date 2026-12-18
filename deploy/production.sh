#!/usr/bin/env bash
# 仅用于单机生产 Compose。旧进程仍会写旧表，首次切换前必须停止它们，不能只依赖 depends_on。
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
export IMAGE_TAG="${IMAGE_TAG:?缺少 IMAGE_TAG}"
exec 9<.
flock -n 9 || { echo '部署目录已被锁定，终止本次部署' >&2; exit 1; }

compose() {
  docker compose -f docker-compose.yml -f docker-compose.prod.yml "$@"
}

# 从容器内的本地套接字访问固定的生产库，避免在宿主机展开连接串或输出凭据。
query() {
  compose exec -T postgres psql -X -qAt -v ON_ERROR_STOP=1 -U mendao -d mendao
}

schema_state() {
  query <<'SQL'
SELECT to_regclass('public.platform_migrations') IS NOT NULL AS ledger,
       EXISTS (SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace
               AND relkind IN ('r','p') AND relname <> 'platform_migrations') AS populated \gset
\if :ledger
BEGIN;
SET LOCAL lock_timeout = '5s';
-- 与迁移器的 SHARE ROW EXCLUSIVE 互斥，不能把正在提交的账表误读为未升级。
LOCK TABLE public.platform_migrations IN SHARE MODE;
SELECT CASE WHEN bool_or(name = '0055_atomic_media_and_usage.sql') THEN 'current'
            WHEN count(*) > 0 THEN 'legacy-' || md5(string_agg(name, ',' ORDER BY name))
            WHEN :'populated'::boolean THEN 'unknown'
            ELSE 'empty' END
FROM public.platform_migrations;
COMMIT;
\elif :populated
SELECT 'unknown';
\else
SELECT 'empty';
\endif
SQL
}

# 包含 compose run 遗留的一次性容器。任何不确定状态都不能自动恢复旧写入端。
active_migrations() {
  compose ps --all -q --status running --status restarting --status paused --status created migrate
}

restore_previous() {
  local status=$? active after
  trap - EXIT
  if (( status != 0 && ${#running[@]} != 0 )); then
    if active=$(active_migrations) && [[ -z "$active" ]] &&
       after=$(schema_state) && [[ "$after" == "$before" ]]; then
      echo '升级失败，迁移记录未变化，恢复原有容器' >&2
      docker start "${running[@]}" || echo '原容器启动失败，请人工检查' >&2
    else
      echo '迁移仍在运行、已生效或状态不明，拒绝启动旧版，请人工检查' >&2
    fi
  fi
  exit "$status"
}

compose pull
# 旧库可能已停服。先只启动数据库，不改动运行中实例，也不拉起迁移或写入端。
compose up -d --no-recreate --wait --wait-timeout 150 postgres
active=$(active_migrations)
[[ -z "$active" ]] || { echo '已有迁移容器，拒绝并行部署' >&2; exit 1; }
before=$(schema_state)
case "$before" in
  empty|current) ;;
  legacy-*)
    backup=$(mktemp -d "${HOME:?}/mendao-before-0055.XXXXXXXX")
    echo "维护窗口备份目录 $backup"
    ids=$(compose ps -q api gateway)
    running=()
    while read -r id; do
      if [[ -n "$id" ]]; then running+=("$id"); fi
    done <<< "$ids"
    trap restore_previous EXIT

    # 两个服务均响应 SIGTERM，停止接入并执行 Shutdown。强制终止或仍有写入端时禁止迁移。
    if (( ${#running[@]} )); then
      compose stop --timeout 60 api gateway
      for id in "${running[@]}"; do
        state=$(docker inspect --format '{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}}' "$id")
        [[ "$state" == 'exited 0 false' ]] || { echo '旧进程未正常退出' >&2; exit 1; }
      done
    fi
    ids=$(compose ps -q api gateway)
    [[ -z "$ids" ]] || { echo '仍有旧实例在运行' >&2; exit 1; }
    sessions=$(query <<'SQL'
SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()
  AND pid <> pg_backend_pid() AND backend_type = 'client backend';
SQL
    )
    [[ "$sessions" == 0 ]] || { echo '存在未排空的数据库连接，停止迁移' >&2; exit 1; }

    compose exec -T postgres pg_dump -U mendao -d mendao -Fc > "$backup/database.partial"
    # --list 仅检查目录，再完整解码一次，避免把截断的归档误当成有效备份。
    compose exec -T postgres pg_restore --list < "$backup/database.partial" > /dev/null
    compose exec -T postgres pg_restore --file=/dev/null < "$backup/database.partial"
    mv "$backup/database.partial" "$backup/database.dump"

    compose run --rm -T --no-deps migrate
    after=$(schema_state)
    [[ "$after" == current ]] || { echo '迁移未完成，缺少 0055 记录' >&2; exit 1; }
    trap - EXIT
    ;;
  *) echo '数据库存在未识别的旧表或迁移状态未知，停止部署' >&2; exit 1 ;;
esac

# 空库、已升级的库沿用默认依赖顺序；维护窗口后的重复 migrate 由迁移账表幂等处理。
compose up -d --remove-orphans
