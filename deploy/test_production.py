"""Run production.sh with a stub Docker CLI, never the host's Compose project."""
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).with_name("production.sh").resolve()
FAKE_DOCKER = r'''#!/usr/bin/env bash
set -eu
echo "$*" >> "$HOME/steps"
if [[ $1 == start ]]; then exit 0; fi
if [[ $1 == inspect ]]; then
  echo "${CONTAINER_STATE:-exited 0 false}"
  exit 0
fi
[[ "$*" == 'compose -f docker-compose.yml -f docker-compose.prod.yml '* ]]
shift 5
case "$*" in
  pull|'up -d --no-recreate --wait --wait-timeout 150 postgres') ;;
  'ps --all -q '*)
    if [[ -f "$HOME/migrating" ]]; then echo busy; fi ;;
  'exec -T postgres psql '*)
    sql=$(cat)
    if [[ "$sql" == *pg_stat_activity* ]]; then
      echo "${SESSIONS:-0}"
    else
      [[ "$sql" == *0055_atomic_media_and_usage.sql* ]]
      cat "$HOME/state"
    fi ;;
  'ps -q api gateway')
    if [[ ! -f "$HOME/stopped" ]]; then printf '%s\n' "$RUNNING"; fi ;;
  'stop --timeout 60 api gateway') touch "$HOME/stopped" ;;
  'exec -T postgres pg_dump -U mendao -d mendao -Fc')
    printf 'archive'
    [[ "${FAIL:-}" != dump ]] ;;
  'exec -T postgres pg_restore --list')
    [[ "$(cat)" == archive && "${FAIL:-}" != list ]] ;;
  'exec -T postgres pg_restore --file=/dev/null')
    [[ "$(cat)" == archive && "${FAIL:-}" != restore ]] ;;
  'run --rm -T --no-deps migrate')
    case "${FAIL:-}" in
      migration) exit 3 ;;
      pending) touch "$HOME/migrating"; exit 4 ;;
      changed) echo legacy-2 > "$HOME/state"; exit 5 ;;
      unknown) rm "$HOME/state"; exit 6 ;;
      unchanged) exit 0 ;;
    esac
    echo current > "$HOME/state"
    [[ "${FAIL:-}" != after_commit ]] ;;
  'up -d --remove-orphans') [[ "${FAIL:-}" != startup ]] ;;
  *) echo "unexpected command $*" >&2; exit 91 ;;
esac
'''


class ProductionTests(unittest.TestCase):
    def deploy(self, state="legacy-1", running="id-api\nid-gateway", fail="", **env):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        home = Path(directory.name)
        (home / "state").write_text(state)
        (home / "docker").write_text(FAKE_DOCKER)
        # macOS lacks util-linux flock. Linux CI exercises the real lock.
        if os.uname().sysname == "Darwin":
            (home / "flock").write_text("#!/bin/sh\nexit 0\n")
            (home / "flock").chmod(0o700)
        (home / "docker").chmod(0o700)
        output = subprocess.run(
            ["bash", str(SCRIPT)], text=True, capture_output=True, timeout=15,
            env={"HOME": str(home), "PATH": f"{home}:/usr/bin:/bin", "IMAGE_TAG": "test",
                 "RUNNING": running, "FAIL": fail, **env},
        )
        self.assertEqual(output.returncode == 0, not fail, output.stderr)
        self.assertNotIn("unexpected command", output.stderr)
        self.home = home
        return (home / "steps").read_text()

    def test_empty_and_current_skip_maintenance(self):
        for state in ("empty", "current"):
            with self.subTest(state=state):
                log = self.deploy(state)
                self.assertNotIn("stop ", log)
                self.assertNotIn("pg_dump", log)
                self.assertNotIn("run --rm", log)
                self.assertIn("up -d --remove-orphans", log)

    def test_unknown_schema_fails_closed(self):
        log = self.deploy("unknown", fail="schema")
        self.assertNotIn("stop ", log)
        self.assertNotIn("up -d --remove-orphans", log)

    def test_upgrade_order_and_archive_permissions(self):
        log = self.deploy()
        markers = ["pull", "--no-recreate", "psql", "stop --timeout", "inspect", "pg_dump",
                   "pg_restore --list", "pg_restore --file", "run --rm", "up -d --remove-orphans"]
        positions = [log.index(marker) for marker in markers]
        self.assertEqual(positions, sorted(positions))
        self.assertNotIn("start id-", log)
        dump, = self.home.glob("mendao-before-0055.*/database.dump")
        self.assertEqual(stat.S_IMODE(dump.parent.stat().st_mode), 0o700)
        self.assertEqual(stat.S_IMODE(dump.stat().st_mode), 0o600)

    def test_stopped_legacy_still_needs_archive(self):
        for fail in ("", "migration"):
            with self.subTest(fail=fail):
                log = self.deploy(running="", fail=fail)
                self.assertNotIn("stop ", log)
                self.assertIn("pg_dump", log)
                self.assertIn("run --rm", log)
                self.assertNotIn("start ", log)

    def test_abort_on_failed_drain_or_invalid_backup(self):
        for failure, extras in (("sessions", {"SESSIONS": "1"}),
                                ("kill", {"CONTAINER_STATE": "exited 137 true"}),
                                ("dump", {}), ("list", {}), ("restore", {})):
            with self.subTest(failure=failure):
                log = self.deploy(fail=failure, running="id-api", **extras)
                self.assertIn("start id-api\n", log)
                self.assertNotIn("run --rm", log)
                self.assertNotIn("up -d --remove-orphans", log)
                self.assertFalse(list(self.home.glob("*/database.dump")))

    def test_recovery_only_before_schema_switch(self):
        for failure in ("migration", "unchanged", "pending", "changed", "unknown", "after_commit", "startup"):
            with self.subTest(failure=failure):
                log = self.deploy(fail=failure)
                self.assertIn("run --rm", log)
                self.assertEqual("start id-api id-gateway" in log, failure in ("migration", "unchanged"))
                self.assertEqual("up -d --remove-orphans" in log, failure == "startup")


if __name__ == "__main__":
    unittest.main()
