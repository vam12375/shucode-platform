package store

import (
	"context"
	"encoding/json"
	"sort"
)

type PortraitUsage struct {
	TeamID    string `json:"teamId"`
	ID        string `json:"id"`
	RequestID string `json:"requestId,omitempty"`
	Key       string `json:"key"`
	ModelID   string `json:"modelId"`
	Name      string `json:"name"`
	Group     string `json:"group"`
	Status    string `json:"status"`
	Entry     string `json:"entry"`
	CreatedAt string `json:"createdAt"`
}

func (s *PostgresStore) ListPortraitUsage(ctx context.Context, team string) ([]PortraitUsage, error) {
	rows, err := s.pool.Query(ctx, `
 SELECT team_id, project_id, COALESCE(payload->>'status',''), COALESCE(payload->>'createdAt',''),
 COALESCE(payload->>'portraitName',''), COALESCE(payload->>'portraitGroup',''),
 CASE WHEN canvas THEN 'canvas' ELSE 'batch' END, src->>'portraitKey', COALESCE(src->>'modelId',''),
 CASE WHEN canvas THEN '' ELSE COALESCE(src->>'requestId','') END
 FROM media_projects
 CROSS JOIN LATERAL (SELECT COALESCE(payload#>>'{canvas,portraitKey}','') <> '' AS canvas) kind
 CROSS JOIN LATERAL (SELECT CASE WHEN canvas THEN payload->'canvas' ELSE payload->'agentGeneration' END AS src) request
 WHERE ($1='' OR team_id=$1) AND (canvas OR (src->>'entry'='batch' AND src->>'portraitKey'<>''))
 ORDER BY seq DESC`, team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PortraitUsage{}
	for rows.Next() {
		var v PortraitUsage
		if err := rows.Scan(&v.TeamID, &v.ID, &v.Status, &v.CreatedAt, &v.Name, &v.Group, &v.Entry, &v.Key, &v.ModelID, &v.RequestID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *memoryStore) ListPortraitUsage(ctx context.Context, team string) ([]PortraitUsage, error) {
	s.mu.Lock()
	records := make([]memoryMediaProject, 0)
	for _, p := range s.mediaProjects {
		if team == "" || p.teamID == team {
			records = append(records, *p)
		}
	}
	s.mu.Unlock()
	sort.Slice(records, func(i, j int) bool { return records[i].seq > records[j].seq })
	type reference struct{ PortraitKey, ModelID, Entry, RequestID string }
	out := []PortraitUsage{}
	for _, p := range records {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var data struct {
			Canvas, AgentGeneration                        reference
			Status, CreatedAt, PortraitName, PortraitGroup string
		}
		if err := json.Unmarshal(p.payload, &data); err != nil {
			return nil, err
		}
		v := PortraitUsage{TeamID: p.teamID, ID: p.projectID, Status: data.Status, CreatedAt: data.CreatedAt, Name: data.PortraitName, Group: data.PortraitGroup}
		if c := data.Canvas; c.PortraitKey != "" {
			v.Entry, v.Key, v.ModelID = "canvas", c.PortraitKey, c.ModelID
		} else if a := data.AgentGeneration; a.Entry == "batch" && a.PortraitKey != "" {
			v.Entry, v.Key, v.ModelID, v.RequestID = "batch", a.PortraitKey, a.ModelID, a.RequestID
		} else {
			continue
		}
		out = append(out, v)
	}
	return out, nil
}
