package store

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

type MediaProjectCheck struct {
	Key        string
	Generation int64
	Value      []byte
}

type memoryMediaProjectCheck struct {
	dueAt      time.Time
	generation int64
}

// 调度版本独立于公开项目版本。项目写入和归档墓碑都会唤醒，迟到的休眠回执不能覆盖其中任何一个。
func (s *memoryStore) wakeMediaProject(key string) {
	if strings.HasPrefix(key, "media:project:") {
		s.mediaProjectGeneration++
		s.mediaProjectChecks[key] = memoryMediaProjectCheck{dueAt: time.Now(), generation: s.mediaProjectGeneration}
	}
}

func (s *memoryStore) wakeDeletedMediaArchive(teamID, assetID string) {
	for key, proj := range s.mediaProjects {
		if proj.teamID != teamID {
			continue
		}
		var project struct {
			TeamAssetArchives []struct {
				TeamAssetID string `json:"teamAssetId"`
			} `json:"teamAssetArchives"`
		}
		if json.Unmarshal(proj.payload, &project) != nil {
			continue
		}
		for _, archive := range project.TeamAssetArchives {
			if archive.TeamAssetID == assetID {
				s.wakeMediaProject(key)
				break
			}
		}
	}
}

func (s *memoryStore) ListDueMediaProjectChecks(ctx context.Context, now time.Time, perQueueLimit int) ([]MediaProjectCheck, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for key, check := range s.mediaProjectChecks {
		if !check.dueAt.After(now) {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := s.mediaProjectChecks[keys[i]].dueAt, s.mediaProjectChecks[keys[j]].dueAt
		if a.Equal(b) {
			return keys[i] < keys[j]
		}
		return a.Before(b)
	})
	var results []MediaProjectCheck
	for _, key := range keys[:min(max(perQueueLimit, 0), len(keys))] {
		var raw []byte
		if p, ok := s.mediaProjects[key]; ok {
			raw = append([]byte(nil), p.payload...)
		} else if cfg, ok := s.config[key]; ok {
			raw = append([]byte(nil), cfg...)
		}
		results = append(results, MediaProjectCheck{Key: key, Generation: s.mediaProjectChecks[key].generation, Value: raw})
	}
	return results, nil
}

func (s *memoryStore) ScheduleMediaProjectCheck(ctx context.Context, key string, generation int64, next time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	check, ok := s.mediaProjectChecks[key]
	if ok && check.generation == generation {
		if next.IsZero() {
			delete(s.mediaProjectChecks, key)
		} else {
			s.mediaProjectGeneration++
			s.mediaProjectChecks[key] = memoryMediaProjectCheck{dueAt: next, generation: s.mediaProjectGeneration}
		}
	}
	return nil
}

func (s *PostgresStore) ListDueMediaProjectChecks(ctx context.Context, now time.Time, perQueueLimit int) ([]MediaProjectCheck, error) {
	// 首次升级按独立批次恢复历史记录。大量旧项目既不会挡住刚写入的任务，也能在持续有实时任务时完成回填。
	rows, err := s.pool.Query(ctx, `SELECT due.project_key, due.generation, proj.payload FROM (
        (SELECT project_key,generation,due_at,backfill FROM media_project_checks
         WHERE NOT backfill AND due_at <= $1 ORDER BY due_at,project_key LIMIT $2)
        UNION ALL
        (SELECT project_key,generation,due_at,backfill FROM media_project_checks
         WHERE backfill AND due_at <= $1 ORDER BY due_at,project_key LIMIT $2)
        ) due JOIN media_projects proj ON proj.project_key=due.project_key
        ORDER BY due.backfill,due.due_at,due.project_key`, now, max(perQueueLimit, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []MediaProjectCheck
	for rows.Next() {
		var item MediaProjectCheck
		if err := rows.Scan(&item.Key, &item.Generation, &item.Value); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *PostgresStore) ScheduleMediaProjectCheck(ctx context.Context, key string, generation int64, next time.Time) error {
	if next.IsZero() {
		_, err := s.pool.Exec(ctx, `DELETE FROM media_project_checks WHERE project_key=$1 AND generation=$2`, key, generation)
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE media_project_checks SET due_at=$3,generation=DEFAULT,backfill=false WHERE project_key=$1 AND generation=$2`, key, generation, next)
	return err
}
