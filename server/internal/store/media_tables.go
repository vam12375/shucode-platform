package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	mediaProjectKeyPrefix = "media:project:"
	mediaAssetsKeyPrefix  = "media:assets:"
	mediaProjectsIndexKey = "media:projects:v1"
)

// MediaAssetRow 表示 media_assets 规范化表中的单条资产记录，payload 承载完整序列化 JSON（含管理/删除申请字段）。
type MediaAssetRow struct {
	TeamID       string
	AssetID      string
	Name         string
	Product      string
	Kind         string
	Mime         string
	Size         int64
	Checksum     string
	Internal     bool
	UploaderID   string
	UploaderName string
	DeletedAt    string
	Payload      []byte
	Seq          int64
}

// MediaProjectRow 表示 media_projects 规范化表中的单个媒体项目记录。
type MediaProjectRow struct {
	TeamID     string
	ProjectID  string
	ProjectKey string
	Status     string
	Version    int64
	Payload    []byte
	Seq        int64
}

func parseMediaProjectKey(key string) (teamID, projectID string, ok bool) {
	if !strings.HasPrefix(key, mediaProjectKeyPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(key, mediaProjectKeyPrefix)
	idx := strings.IndexByte(rest, ':')
	if idx <= 0 || idx >= len(rest)-1 {
		return "", "", false
	}
	return rest[:idx], rest[idx+1:], true
}

func parseMediaAssetsKey(key string) (teamID string, ok bool) {
	if !strings.HasPrefix(key, mediaAssetsKeyPrefix) {
		return "", false
	}
	teamID = strings.TrimPrefix(key, mediaAssetsKeyPrefix)
	return teamID, teamID != ""
}

func extractMediaProjectMeta(teamID, projectID string, payload []byte) (status string, version int64) {
	var meta struct {
		Status  string `json:"status"`
		Version int64  `json:"version"`
	}
	_ = json.Unmarshal(payload, &meta)
	if meta.Version <= 0 {
		meta.Version = 1
	}
	return meta.Status, meta.Version
}

func extractMediaAssetMeta(teamID string, payload []byte) (MediaAssetRow, error) {
	var meta struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		Product      string `json:"product"`
		Kind         string `json:"kind"`
		Mime         string `json:"mime"`
		Size         int64  `json:"size"`
		Checksum     string `json:"checksum"`
		Internal     bool   `json:"internal"`
		UploaderID   string `json:"uploaderId"`
		UploaderName string `json:"uploaderName"`
		DeletedAt    string `json:"deletedAt"`
	}
	if err := json.Unmarshal(payload, &meta); err != nil {
		return MediaAssetRow{}, err
	}
	return MediaAssetRow{
		TeamID:       teamID,
		AssetID:      meta.ID,
		Name:         meta.Name,
		Product:      meta.Product,
		Kind:         meta.Kind,
		Mime:         meta.Mime,
		Size:         meta.Size,
		Checksum:     meta.Checksum,
		Internal:     meta.Internal,
		UploaderID:   meta.UploaderID,
		UploaderName: meta.UploaderName,
		DeletedAt:    meta.DeletedAt,
		Payload:      append([]byte(nil), payload...),
	}, nil
}

// ---- PostgresStore 规范化媒体表操作 ----

func (s *PostgresStore) GetMediaProject(ctx context.Context, teamID, projectID string) ([]byte, error) {
	var payload []byte
	err := s.pool.QueryRow(ctx, `SELECT payload FROM media_projects WHERE team_id = $1 AND project_id = $2`, teamID, projectID).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return payload, err
}

func (s *PostgresStore) ListMediaProjects(ctx context.Context, teamID string) ([][]byte, error) {
	var rows pgx.Rows
	var err error
	if teamID != "" {
		rows, err = s.pool.Query(ctx, `SELECT payload FROM media_projects WHERE team_id = $1 ORDER BY seq ASC`, teamID)
	} else {
		rows, err = s.pool.Query(ctx, `SELECT payload FROM media_projects ORDER BY seq ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]byte{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		out = append(out, payload)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CompareAndSwapMediaProject(ctx context.Context, teamID, projectID string, expected, value []byte) (bool, error) {
	if !json.Valid(value) || (expected != nil && !json.Valid(expected)) {
		return false, fmt.Errorf("配置必须是合法 JSON")
	}
	key := mediaProjectKeyPrefix + teamID + ":" + projectID
	status, version := extractMediaProjectMeta(teamID, projectID, value)
	if expected == nil {
		tag, err := s.pool.Exec(ctx, `
			INSERT INTO media_projects (team_id, project_id, project_key, status, version, payload, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, now(), now())
			ON CONFLICT (team_id, project_id) DO NOTHING`,
			teamID, projectID, key, status, version, value)
		if err != nil {
			return false, err
		}
		return tag.RowsAffected() > 0, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE media_projects
		SET status = $4, version = $5, payload = $6::jsonb, updated_at = now()
		WHERE team_id = $1 AND project_id = $2 AND payload = $3::jsonb`,
		teamID, projectID, expected, status, version, value)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PostgresStore) setMediaProjectRaw(ctx context.Context, teamID, projectID string, value []byte) error {
	key := mediaProjectKeyPrefix + teamID + ":" + projectID
	status, version := extractMediaProjectMeta(teamID, projectID, value)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO media_projects (team_id, project_id, project_key, status, version, payload, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, now(), now())
		ON CONFLICT (team_id, project_id) DO UPDATE
		SET status = EXCLUDED.status, version = EXCLUDED.version, payload = EXCLUDED.payload, updated_at = now()`,
		teamID, projectID, key, status, version, value)
	return err
}

func (s *PostgresStore) GetMediaAsset(ctx context.Context, teamID, assetID string) ([]byte, error) {
	var payload []byte
	err := s.pool.QueryRow(ctx, `SELECT payload FROM media_assets WHERE team_id = $1 AND asset_id = $2`, teamID, assetID).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return payload, err
}

func (s *PostgresStore) ListMediaAssets(ctx context.Context, teamID string, includeDeleted bool) ([][]byte, error) {
	query := `SELECT payload FROM media_assets WHERE team_id = $1 ORDER BY seq ASC`
	if !includeDeleted {
		query = `SELECT payload FROM media_assets WHERE team_id = $1 AND deleted_at = '' ORDER BY seq ASC`
	}
	rows, err := s.pool.Query(ctx, query, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]byte{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		out = append(out, payload)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CountMediaAssets(ctx context.Context, teamID string) (int, error) {
	var count int
	err := s.pool.QueryRow(ctx, `SELECT COALESCE((SELECT asset_count FROM media_asset_counts WHERE team_id = $1), 0)`, teamID).Scan(&count)
	return count, err
}

func (s *PostgresStore) InsertMediaAssetIfAbsent(ctx context.Context, teamID, assetID string, payload []byte, maxCount int) (inserted bool, existing []byte, err error) {
	if !json.Valid(payload) {
		return false, nil, fmt.Errorf("配置必须是合法 JSON")
	}
	meta, err := extractMediaAssetMeta(teamID, payload)
	if err != nil {
		return false, nil, err
	}
	meta.AssetID = assetID

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, nil, err
	}
	defer tx.Rollback(ctx)

	// 新 ID 尚无可锁的记录。只有实际插入才触发团队计数行更新，
	// 计数锁持有至提交；超限回滚同时撤销资产和计数。重复请求不消耗名额。
	for {
		tag, err := tx.Exec(ctx, `
			INSERT INTO media_assets (
				team_id, asset_id, name, product, kind, mime, size, checksum, internal,
				uploader_id, uploader_name, deleted_at, payload, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,now(),now())
			ON CONFLICT (team_id,asset_id) DO NOTHING`,
			meta.TeamID, meta.AssetID, meta.Name, meta.Product, meta.Kind, meta.Mime, meta.Size, meta.Checksum, meta.Internal,
			meta.UploaderID, meta.UploaderName, meta.DeletedAt, meta.Payload)
		if err != nil {
			return false, nil, err
		}
		if tag.RowsAffected() == 0 {
			var current []byte
			err = tx.QueryRow(ctx, `SELECT payload FROM media_assets WHERE team_id=$1 AND asset_id=$2 FOR SHARE`, teamID, assetID).Scan(&current)
			if errors.Is(err, pgx.ErrNoRows) {
				// 冲突行被另一事务物理删除，沿用本连接重试。
				continue
			}
			if err != nil {
				return false, nil, err
			}
			return false, current, tx.Commit(ctx)
		}
		if maxCount > 0 {
			var total int
			if err := tx.QueryRow(ctx, `SELECT asset_count FROM media_asset_counts WHERE team_id=$1`, teamID).Scan(&total); err != nil {
				return false, nil, err
			}
			if total > maxCount {
				return false, nil, ErrMediaAssetLimit
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return false, nil, err
		}
		return true, nil, nil
	}
}

func (s *PostgresStore) CompareAndSwapMediaAsset(ctx context.Context, teamID, assetID string, expected, value []byte, maxCount int) (bool, error) {
	if !json.Valid(value) || (expected != nil && !json.Valid(expected)) {
		return false, fmt.Errorf("配置必须是合法 JSON")
	}
	meta, err := extractMediaAssetMeta(teamID, value)
	if err != nil {
		return false, err
	}
	meta.AssetID = assetID
	if expected == nil {
		inserted, _, err := s.InsertMediaAssetIfAbsent(ctx, teamID, assetID, value, maxCount)
		return inserted, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE media_assets
		SET name = $4, product = $5, kind = $6, mime = $7, size = $8, checksum = $9,
			internal = $10, uploader_id = $11, uploader_name = $12, deleted_at = $13,
			payload = $14::jsonb, updated_at = now()
		WHERE team_id = $1 AND asset_id = $2 AND payload = $3::jsonb`,
		meta.TeamID, meta.AssetID, expected,
		meta.Name, meta.Product, meta.Kind, meta.Mime, meta.Size, meta.Checksum,
		meta.Internal, meta.UploaderID, meta.UploaderName, meta.DeletedAt, meta.Payload)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PostgresStore) DeleteActiveMediaAsset(ctx context.Context, teamID, assetID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM media_assets WHERE team_id = $1 AND asset_id = $2 AND deleted_at = ''`, teamID, assetID)
	return err
}

func (s *PostgresStore) FindMediaAssetByDeletionRequest(ctx context.Context, teamID, requestID string) (string, []byte, error) {
	filter, err := json.Marshal([]map[string]string{{"id": requestID}})
	if err != nil {
		return "", nil, err
	}
	var assetID string
	var payload []byte
	err = s.pool.QueryRow(ctx, `
		SELECT asset_id, payload
		FROM media_assets
		WHERE team_id = $1
		  AND payload ? 'deletionRequests'
		  AND (payload->'deletionRequests') @> $2::jsonb
		LIMIT 1`, teamID, filter).Scan(&assetID, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	return assetID, payload, err
}

// 兼容层：供遗留测试或外部工具按 platform_config key 访问 media:project:* / media:assets:<team> / media:projects:v1 时，
// 透明映射到规范化关系表 media_projects / media_assets。
func (s *PostgresStore) getMediaCompatConfigValue(ctx context.Context, key string) ([]byte, bool, error) {
	if teamID, projectID, ok := parseMediaProjectKey(key); ok {
		val, err := s.GetMediaProject(ctx, teamID, projectID)
		return val, true, err
	}
	if teamID, ok := parseMediaAssetsKey(key); ok {
		items, err := s.ListMediaAssets(ctx, teamID, true)
		if err != nil || len(items) == 0 {
			return nil, true, err
		}
		raw, err := marshalJSONRawArray(items)
		return raw, true, err
	}
	if key == mediaProjectsIndexKey {
		rows, err := s.pool.Query(ctx, `SELECT project_key FROM media_projects ORDER BY seq ASC`)
		if err != nil {
			return nil, true, err
		}
		defer rows.Close()
		var keys []string
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return nil, true, err
			}
			keys = append(keys, k)
		}
		if err := rows.Err(); err != nil {
			return nil, true, err
		}
		if len(keys) == 0 {
			return nil, true, nil
		}
		raw, err := json.Marshal(keys)
		return raw, true, err
	}
	return nil, false, nil
}

func (s *PostgresStore) setMediaCompatConfigValue(ctx context.Context, key string, value []byte) (bool, error) {
	if teamID, projectID, ok := parseMediaProjectKey(key); ok {
		return true, s.setMediaProjectRaw(ctx, teamID, projectID, value)
	}
	if teamID, ok := parseMediaAssetsKey(key); ok {
		var items []json.RawMessage
		if err := json.Unmarshal(value, &items); err != nil {
			return true, err
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return true, err
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `DELETE FROM media_assets WHERE team_id = $1`, teamID); err != nil {
			return true, err
		}
		for _, item := range items {
			meta, err := extractMediaAssetMeta(teamID, item)
			if err != nil {
				return true, err
			}
			if meta.AssetID == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO media_assets (
					team_id, asset_id, name, product, kind, mime, size, checksum, internal,
					uploader_id, uploader_name, deleted_at, payload, created_at, updated_at
				) VALUES (
					$1, $2, $3, $4, $5, $6, $7, $8, $9,
					$10, $11, $12, $13::jsonb, now(), now()
				)
				ON CONFLICT (team_id, asset_id) DO UPDATE
				SET name = EXCLUDED.name, product = EXCLUDED.product, kind = EXCLUDED.kind,
					mime = EXCLUDED.mime, size = EXCLUDED.size, checksum = EXCLUDED.checksum,
					internal = EXCLUDED.internal, uploader_id = EXCLUDED.uploader_id,
					uploader_name = EXCLUDED.uploader_name, deleted_at = EXCLUDED.deleted_at,
					payload = EXCLUDED.payload, updated_at = now()`,
				meta.TeamID, meta.AssetID, meta.Name, meta.Product, meta.Kind, meta.Mime, meta.Size, meta.Checksum, meta.Internal,
				meta.UploaderID, meta.UploaderName, meta.DeletedAt, meta.Payload); err != nil {
				return true, err
			}
		}
		return true, tx.Commit(ctx)
	}
	if key == mediaProjectsIndexKey {
		var keys []string
		if err := json.Unmarshal(value, &keys); err != nil {
			return true, err
		}
		if len(keys) == 0 {
			return true, nil
		}
		_, err := s.pool.Exec(ctx, `
			WITH ord AS (
				SELECT elem AS project_key, idx
				FROM unnest($1::text[]) WITH ORDINALITY AS t(elem, idx)
			)
			UPDATE media_projects p
			SET seq = ord.idx
			FROM ord
			WHERE p.project_key = ord.project_key`, keys)
		return true, err
	}
	return false, nil
}

func (s *PostgresStore) casMediaCompatConfigValue(ctx context.Context, key string, expected, value []byte) (bool, bool, error) {
	if teamID, projectID, ok := parseMediaProjectKey(key); ok {
		changed, err := s.CompareAndSwapMediaProject(ctx, teamID, projectID, expected, value)
		return true, changed, err
	}
	if key == mediaProjectsIndexKey {
		return true, true, nil
	}
	return false, false, nil
}

func marshalJSONRawArray(items [][]byte) ([]byte, error) {
	raws := make([]json.RawMessage, len(items))
	for i, item := range items {
		raws[i] = json.RawMessage(item)
	}
	return json.Marshal(raws)
}

// ---- memoryStore 规范化媒体表操作（与 PostgresStore 同语义） ----

type memoryMediaProject struct {
	teamID     string
	projectID  string
	projectKey string
	payload    []byte
	seq        int64
}

type memoryMediaAsset struct {
	teamID    string
	assetID   string
	deletedAt string
	payload   []byte
	seq       int64
}

func (s *memoryStore) ensureMediaTablesLocked() {
	if s.mediaProjects == nil {
		s.mediaProjects = map[string]*memoryMediaProject{}
	}
	if s.mediaAssets == nil {
		s.mediaAssets = map[string]map[string]*memoryMediaAsset{}
	}
}

func (s *memoryStore) GetMediaProject(_ context.Context, teamID, projectID string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := mediaProjectKeyPrefix + teamID + ":" + projectID
	if p, ok := s.mediaProjects[key]; ok {
		return append([]byte(nil), p.payload...), nil
	}
	return nil, nil
}

func (s *memoryStore) ListMediaProjects(_ context.Context, teamID string) ([][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]*memoryMediaProject, 0, len(s.mediaProjects))
	for _, p := range s.mediaProjects {
		if teamID != "" && p.teamID != teamID {
			continue
		}
		rows = append(rows, p)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].seq < rows[j].seq })
	out := make([][]byte, 0, len(rows))
	for _, p := range rows {
		out = append(out, append([]byte(nil), p.payload...))
	}
	return out, nil
}

func (s *memoryStore) CompareAndSwapMediaProject(_ context.Context, teamID, projectID string, expected, value []byte) (bool, error) {
	if !json.Valid(value) || (expected != nil && !json.Valid(expected)) {
		return false, fmt.Errorf("配置必须是合法 JSON")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureMediaTablesLocked()
	key := mediaProjectKeyPrefix + teamID + ":" + projectID
	cur, exists := s.mediaProjects[key]
	if expected == nil {
		if exists {
			return false, nil
		}
		s.mediaSeq++
		s.mediaProjects[key] = &memoryMediaProject{
			teamID:     teamID,
			projectID:  projectID,
			projectKey: key,
			payload:    append([]byte(nil), value...),
			seq:        s.mediaSeq,
		}
		s.wakeMediaProject(key)
		return true, nil
	}
	if !exists {
		return false, nil
	}
	a, err := configJSONValue(cur.payload)
	if err != nil {
		return false, err
	}
	b, err := configJSONValue(expected)
	if err != nil {
		return false, err
	}
	if !configJSONEqual(a, b) {
		return false, nil
	}
	cur.payload = append([]byte(nil), value...)
	s.wakeMediaProject(key)
	return true, nil
}

func (s *memoryStore) setMediaProjectLocked(teamID, projectID string, value []byte) {
	s.ensureMediaTablesLocked()
	key := mediaProjectKeyPrefix + teamID + ":" + projectID
	if cur, exists := s.mediaProjects[key]; exists {
		cur.payload = append([]byte(nil), value...)
	} else {
		s.mediaSeq++
		s.mediaProjects[key] = &memoryMediaProject{
			teamID:     teamID,
			projectID:  projectID,
			projectKey: key,
			payload:    append([]byte(nil), value...),
			seq:        s.mediaSeq,
		}
	}
	s.wakeMediaProject(key)
}

func (s *memoryStore) GetMediaAsset(_ context.Context, teamID, assetID string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if teamMap, ok := s.mediaAssets[teamID]; ok {
		if a, exists := teamMap[assetID]; exists {
			return append([]byte(nil), a.payload...), nil
		}
	}
	return nil, nil
}

func (s *memoryStore) ListMediaAssets(_ context.Context, teamID string, includeDeleted bool) ([][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	teamMap := s.mediaAssets[teamID]
	rows := make([]*memoryMediaAsset, 0, len(teamMap))
	for _, a := range teamMap {
		if !includeDeleted && a.deletedAt != "" {
			continue
		}
		rows = append(rows, a)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].seq < rows[j].seq })
	out := make([][]byte, 0, len(rows))
	for _, a := range rows {
		out = append(out, append([]byte(nil), a.payload...))
	}
	return out, nil
}

func (s *memoryStore) CountMediaAssets(_ context.Context, teamID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.mediaAssets[teamID]), nil
}

func (s *memoryStore) InsertMediaAssetIfAbsent(_ context.Context, teamID, assetID string, payload []byte, maxCount int) (bool, []byte, error) {
	if !json.Valid(payload) {
		return false, nil, fmt.Errorf("配置必须是合法 JSON")
	}
	meta, err := extractMediaAssetMeta(teamID, payload)
	if err != nil {
		return false, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureMediaTablesLocked()
	teamMap := s.mediaAssets[teamID]
	if teamMap == nil {
		teamMap = map[string]*memoryMediaAsset{}
		s.mediaAssets[teamID] = teamMap
	}
	if existing, ok := teamMap[assetID]; ok {
		return false, append([]byte(nil), existing.payload...), nil
	}
	if maxCount > 0 && len(teamMap) >= maxCount {
		return false, nil, ErrMediaAssetLimit
	}
	s.mediaSeq++
	teamMap[assetID] = &memoryMediaAsset{
		teamID:    teamID,
		assetID:   assetID,
		deletedAt: meta.DeletedAt,
		payload:   append([]byte(nil), payload...),
		seq:       s.mediaSeq,
	}
	return true, nil, nil
}

func (s *memoryStore) CompareAndSwapMediaAsset(_ context.Context, teamID, assetID string, expected, value []byte, maxCount int) (bool, error) {
	if !json.Valid(value) || (expected != nil && !json.Valid(expected)) {
		return false, fmt.Errorf("配置必须是合法 JSON")
	}
	meta, err := extractMediaAssetMeta(teamID, value)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureMediaTablesLocked()
	teamMap := s.mediaAssets[teamID]
	if teamMap == nil {
		teamMap = map[string]*memoryMediaAsset{}
		s.mediaAssets[teamID] = teamMap
	}
	cur, exists := teamMap[assetID]
	if expected == nil {
		if exists {
			return false, nil
		}
		if maxCount > 0 && len(teamMap) >= maxCount {
			return false, ErrMediaAssetLimit
		}
		s.mediaSeq++
		teamMap[assetID] = &memoryMediaAsset{
			teamID:    teamID,
			assetID:   assetID,
			deletedAt: meta.DeletedAt,
			payload:   append([]byte(nil), value...),
			seq:       s.mediaSeq,
		}
		return true, nil
	}
	if !exists {
		return false, nil
	}
	a, err := configJSONValue(cur.payload)
	if err != nil {
		return false, err
	}
	b, err := configJSONValue(expected)
	if err != nil {
		return false, err
	}
	if !configJSONEqual(a, b) {
		return false, nil
	}
	cur.deletedAt = meta.DeletedAt
	cur.payload = append([]byte(nil), value...)
	return true, nil
}

func (s *memoryStore) DeleteActiveMediaAsset(_ context.Context, teamID, assetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if teamMap, ok := s.mediaAssets[teamID]; ok {
		if cur, exists := teamMap[assetID]; exists && cur.deletedAt == "" {
			delete(teamMap, assetID)
		}
	}
	return nil
}

func (s *memoryStore) FindMediaAssetByDeletionRequest(_ context.Context, teamID, requestID string) (string, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	teamMap := s.mediaAssets[teamID]
	rows := make([]*memoryMediaAsset, 0, len(teamMap))
	for _, a := range teamMap {
		rows = append(rows, a)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].seq < rows[j].seq })
	for _, a := range rows {
		var parsed struct {
			DeletionRequests []struct {
				ID string `json:"id"`
			} `json:"deletionRequests"`
		}
		if json.Unmarshal(a.payload, &parsed) != nil {
			continue
		}
		for _, req := range parsed.DeletionRequests {
			if req.ID == requestID {
				return a.assetID, append([]byte(nil), a.payload...), nil
			}
		}
	}
	return "", nil, nil
}

func (s *memoryStore) getMediaCompatConfigValueLocked(key string) ([]byte, bool, error) {
	if teamID, projectID, ok := parseMediaProjectKey(key); ok {
		if p, exists := s.mediaProjects[mediaProjectKeyPrefix+teamID+":"+projectID]; exists {
			return append([]byte(nil), p.payload...), true, nil
		}
		return nil, true, nil
	}
	if teamID, ok := parseMediaAssetsKey(key); ok {
		teamMap := s.mediaAssets[teamID]
		if len(teamMap) == 0 {
			return nil, true, nil
		}
		rows := make([]*memoryMediaAsset, 0, len(teamMap))
		for _, a := range teamMap {
			rows = append(rows, a)
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].seq < rows[j].seq })
		items := make([][]byte, 0, len(rows))
		for _, a := range rows {
			items = append(items, a.payload)
		}
		raw, err := marshalJSONRawArray(items)
		return raw, true, err
	}
	if key == mediaProjectsIndexKey {
		if len(s.mediaProjects) == 0 {
			return nil, true, nil
		}
		rows := make([]*memoryMediaProject, 0, len(s.mediaProjects))
		for _, p := range s.mediaProjects {
			rows = append(rows, p)
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].seq < rows[j].seq })
		keys := make([]string, 0, len(rows))
		for _, p := range rows {
			keys = append(keys, p.projectKey)
		}
		raw, err := json.Marshal(keys)
		return raw, true, err
	}
	return nil, false, nil
}

func (s *memoryStore) setMediaCompatConfigValueLocked(key string, value []byte) (bool, error) {
	if teamID, projectID, ok := parseMediaProjectKey(key); ok {
		s.setMediaProjectLocked(teamID, projectID, value)
		return true, nil
	}
	if teamID, ok := parseMediaAssetsKey(key); ok {
		var items []json.RawMessage
		if err := json.Unmarshal(value, &items); err != nil {
			return true, err
		}
		s.ensureMediaTablesLocked()
		teamMap := map[string]*memoryMediaAsset{}
		for _, item := range items {
			meta, err := extractMediaAssetMeta(teamID, item)
			if err != nil {
				return true, err
			}
			if meta.AssetID == "" {
				continue
			}
			s.mediaSeq++
			teamMap[meta.AssetID] = &memoryMediaAsset{
				teamID:    teamID,
				assetID:   meta.AssetID,
				deletedAt: meta.DeletedAt,
				payload:   append([]byte(nil), item...),
				seq:       s.mediaSeq,
			}
		}
		s.mediaAssets[teamID] = teamMap
		return true, nil
	}
	if key == mediaProjectsIndexKey {
		var keys []string
		if err := json.Unmarshal(value, &keys); err != nil {
			return true, err
		}
		for _, k := range keys {
			if p, ok := s.mediaProjects[k]; ok {
				s.mediaSeq++
				p.seq = s.mediaSeq
			}
		}
		return true, nil
	}
	return false, nil
}
