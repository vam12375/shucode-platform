package media

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

var ErrPortrait = errors.New("portrait_unavailable")
var validPortraitID = regexp.MustCompile("^asset-[A-Za-z0-9_-]{1,120}$")

type portraitRecord struct {
	Id, Name, GroupId, GroupType, ProjectName, AssetType, Status, URL string
}
type portraitPage struct {
	Items     []portraitRecord
	NextToken string
}
type portraitReader func(context.Context, string, map[string]any) (portraitPage, error)

type PortraitGrant struct {
	TeamID   string   `json:"teamId"`
	GroupIDs []string `json:"groupIds"`
	ModelIDs []string `json:"modelIds"`
}
type PortraitOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type PortraitItem struct {
	id      string
	Name    string `json:"name"`
	GroupID string `json:"groupId"`
	Group   string `json:"group"`
	Status  string `json:"status"`
	Preview string `json:"preview,omitempty"`
}
type PortraitSnapshot struct {
	Groups      []PortraitOption `json:"groups"`
	Items       []PortraitItem   `json:"-"`
	LastSuccess string           `json:"lastSuccess"`
	SyncError   string           `json:"syncError"`
	Active      int              `json:"active"`
	Total       int              `json:"total"`
	until       time.Time
	refreshed   time.Time
}
type portraitCache struct {
	refresh  sync.Mutex
	mu       sync.RWMutex
	snapshot PortraitSnapshot
	read     portraitReader
}
type PortraitDirectory struct {
	Project, Provider     string
	Grants                []PortraitGrant
	official, environment bool
	*portraitCache
}

func (d *PortraitDirectory) Snapshot() PortraitSnapshot {
	if d == nil {
		return PortraitSnapshot{Groups: []PortraitOption{}}
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	snap := d.snapshot
	if snap.Groups == nil {
		snap.Groups = []PortraitOption{}
	}
	return snap
}
func (d *PortraitDirectory) grant(team string) (PortraitGrant, bool) {
	if d != nil && team != "" {
		for _, g := range d.Grants {
			if g.TeamID == team && (d.environment || len(g.GroupIDs) > 0 && len(g.ModelIDs) > 0) {
				return g, true
			}
		}
	}
	return PortraitGrant{}, false
}
func (d *PortraitDirectory) Enabled(team string) bool {
	_, ok := d.grant(team)
	return ok
}
func PortraitModel(m Model) bool {
	if m.Kind != "video" || m.Adapter != "" && m.Adapter != "ark" || !strings.HasPrefix(m.UpstreamModel, "doubao-seedance-") || !(seedance20Model(m.UpstreamModel) || seedance25Model(m.UpstreamModel)) || CanvasCapabilitiesFor(m) == nil {
		return false
	}
	for _, r := range m.Routes {
		if r.Enabled && r.ProviderID != m.ProviderID {
			return false
		}
	}
	return true
}
func (d *PortraitDirectory) Supports(team string, m Model) bool {
	g, ok := d.grant(team)
	return ok && d.Provider == m.ProviderID && (d.environment || slices.Contains(g.ModelIDs, m.ID)) && PortraitModel(m)
}
func (d *PortraitDirectory) Key(team string, item PortraitItem) string {
	return batchDigest([]byte(strings.Join([]string{team, d.Provider, d.Project, item.GroupID, item.id}, "\x00")))
}
func (d *PortraitDirectory) List(ctx context.Context, team string, refresh bool) ([]contracts.VideoPortrait, error) {
	out := []contracts.VideoPortrait{}
	grant, ok := d.grant(team)
	if !ok {
		return out, nil
	}
	if err := d.Sync(ctx, refresh); err != nil {
		return nil, err
	}
	snap := d.Snapshot()
	if snap.SyncError != "" {
		return nil, ErrPortrait
	}
	for _, item := range snap.Items {
		if item.Status == "Active" && (d.environment && len(grant.GroupIDs) == 0 || slices.Contains(grant.GroupIDs, item.GroupID)) {
			out = append(out, contracts.VideoPortrait{Key: d.Key(team, item), Name: item.Name, Group: item.Group, Preview: item.Preview})
		}
	}
	return out, nil
}

func (s *Service) resolvePortrait(ctx context.Context, team string, m Model, key string) (string, error) {
	if key == "" {
		return "", nil
	}
	d, err := s.Portraits.Current(ctx)
	if err != nil || len(key) != 64 || !d.Supports(team, m) || s.Provider == nil {
		return "", ErrPortrait
	}
	policy, err := s.Repo.Store.GetTeamPolicy(ctx, team)
	if err != nil || !store.TeamModelAllowed(policy, m.ID) {
		return "", ErrPortrait
	}
	p, err := s.Provider(ctx, m)
	if err != nil || !d.permitsProvider(p) || d.Sync(ctx, false) != nil {
		return "", ErrPortrait
	}
	item, ok := d.find(team, key)
	// 分页期间可能已撤回授权，旧请求不能沿用之前的权限。
	if !ok || !s.Portraits.IsCurrent(ctx, d) {
		return "", ErrPortrait
	}
	return "asset://" + item.id, nil
}
func (d *PortraitDirectory) find(team, key string) (PortraitItem, bool) {
	grant, ok := d.grant(team)
	if !ok {
		return PortraitItem{}, false
	}
	for _, item := range d.Snapshot().Items {
		if item.Status == "Active" && (d.environment && len(grant.GroupIDs) == 0 || slices.Contains(grant.GroupIDs, item.GroupID)) && d.Key(team, item) == key {
			return item, true
		}
	}
	return PortraitItem{}, false
}
func (l *PortraitLibrary) recordRole(ctx context.Context, p *Project, m Model, key string) error {
	d, err := l.Current(ctx)
	if err != nil || !d.Supports(p.TeamID, m) {
		return ErrPortrait
	}
	item, ok := d.find(p.TeamID, key)
	if !ok {
		return ErrPortrait
	}
	p.PortraitName, p.PortraitGroup = item.Name, item.Group
	return nil
}

func (d *PortraitDirectory) pages(ctx context.Context, action string, visit func(portraitRecord)) error {
	filter := map[string]any{"GroupType": "AIGC"}
	req := map[string]any{"ProjectName": d.Project, "Filter": filter, "MaxResults": 100}
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		if ctx.Err() != nil {
			return ErrPortrait
		}
		page, err := d.read(ctx, action, req)
		if err != nil || page.Items == nil || len(page.Items) > 100 {
			return ErrPortrait
		}
		for _, r := range page.Items {
			if r.ProjectName == d.Project && r.Id != "" && (r.GroupType == "" || r.GroupType == "AIGC") {
				visit(r)
			}
		}
		if page.NextToken == "" {
			return nil
		}
		if seen[page.NextToken] {
			return ErrPortrait
		}
		seen[page.NextToken] = true
		req["NextToken"] = page.NextToken
	}
	return ErrPortrait
}

// 同一数据源串行刷新，网络请求不持有配置锁。只发布完整且不可变的快照。
func (d *PortraitDirectory) Sync(ctx context.Context, force bool) error {
	if d == nil {
		return ErrPortrait
	}
	start := time.Now()
	d.refresh.Lock()
	defer d.refresh.Unlock()
	prev := d.Snapshot()
	if ctx.Err() != nil {
		return ErrPortrait
	}
	if time.Now().Before(prev.until) && (!force || prev.refreshed.After(start)) {
		return nil
	}
	next, err := d.fetch(ctx)
	if err != nil {
		next = PortraitSnapshot{LastSuccess: prev.LastSuccess, SyncError: "无法读取方舟目录，请检查项目、只读权限和网络后重试。"}
	} else {
		now := time.Now()
		next.LastSuccess = now.UTC().Format(time.RFC3339)
		next.refreshed = now
		next.until = now.Add(30 * time.Second)
	}
	d.mu.Lock()
	d.snapshot = next
	d.mu.Unlock()
	return err
}
func (d *PortraitDirectory) fetch(ctx context.Context) (PortraitSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var result PortraitSnapshot
	groups := map[string]string{}
	err := d.pages(ctx, "ListAssetGroups", func(r portraitRecord) {
		if r.GroupType == "AIGC" {
			name := strings.TrimSpace(r.Name)
			if name == "" {
				name = r.Id
			}
			groups[r.Id] = name
		}
	})
	if err != nil {
		return result, err
	}
	for id, name := range groups {
		result.Groups = append(result.Groups, PortraitOption{id, name})
	}
	slices.SortFunc(result.Groups, func(a, b PortraitOption) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	seen := map[string]bool{}
	err = d.pages(ctx, "ListAssets", func(r portraitRecord) {
		group, ok := groups[r.GroupId]
		if !ok || !validPortraitID.MatchString(r.Id) || r.AssetType != "Image" || seen[r.Id] {
			return
		}
		seen[r.Id] = true
		name := strings.TrimSpace(r.Name)
		if name == "" {
			name = group + " · " + batchDigest([]byte(r.Id))[:6]
		}
		preview := ""
		if u, e := url.Parse(r.URL); e == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" && strings.HasSuffix(u.Hostname(), ".volces.com") && len(r.URL) <= 8192 {
			preview = r.URL
		}
		if r.Status == "Active" {
			result.Active++
		}
		if r.Status != "Active" && r.Status != "Processing" && r.Status != "Failed" {
			r.Status = "Unknown"
		}
		result.Items = append(result.Items, PortraitItem{id: r.Id, Name: name, GroupID: r.GroupId, Group: group, Status: r.Status, Preview: preview})
	})
	if err != nil || ctx.Err() != nil {
		return PortraitSnapshot{}, ErrPortrait
	}
	result.Total = len(result.Items)
	return result, nil
}
func portraitPrompt(prompt string, n int) (string, error) {
	ref := fmt.Sprintf("图片%d", n+1)
	if strings.Contains(prompt, "@主角") {
		prompt = strings.ReplaceAll(prompt, "@主角", ref)
	} else {
		prompt = ref + "中的人物为主角。\n" + prompt
	}
	if utf8.RuneCountInString(prompt) > maxCanvasPromptChars {
		return "", ErrInvalid
	}
	return prompt, nil
}

func (d *PortraitDirectory) permitsProvider(p Provider) bool {
	return d != nil && (!d.official || strings.TrimRight(p.BaseURL, "/") == "https://ark.cn-beijing.volces.com/api/v3") && (p.Adapter == "" || p.Adapter == "ark")
}

func (s *Service) PortraitModelIDs(ctx context.Context, team string, models []Model) map[string]bool {
	out := map[string]bool{}
	d, err := s.Portraits.Current(ctx)
	if err != nil || !d.Enabled(team) || s.Provider == nil {
		return out
	}
	ready := false
	for _, m := range models {
		if !d.Supports(team, m) {
			continue
		}
		if !ready {
			p, e := s.Provider(ctx, m)
			if e != nil || !d.permitsProvider(p) {
				return out
			}
			ready = true
		}
		out[m.ID] = true
	}
	return out
}
