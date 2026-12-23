package media

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

const PortraitConfigKey = "media:private-portraits:v1"
const PortraitSyncInterval = time.Minute

var ErrPortraitConfig = errors.New("portrait_config_unavailable")

type portraitConfig struct {
	Version   string          `json:"version"`
	Project   string          `json:"project"`
	Provider  string          `json:"providerId"`
	Grants    []PortraitGrant `json:"grants"`
	Encrypted string          `json:"encrypted"`
}
type PortraitDraft struct {
	Project  string          `json:"project"`
	Provider string          `json:"providerId"`
	Version  string          `json:"version"`
	Access   string          `json:"accessKey"`
	Secret   string          `json:"secretKey"`
	Grants   []PortraitGrant `json:"grants"`
}
type portraitKeys struct{ Access, Secret string }
type PortraitLibrary struct {
	db        store.PlatformStore
	box       *crypto.SecretBox
	transport http.RoundTripper
	fallback  *PortraitDirectory
	envKeys   portraitKeys
	mu        sync.Mutex
	current   *PortraitDirectory
	saved     portraitConfig
}

func NewPortraitLibrary(db store.PlatformStore, box *crypto.SecretBox, transport http.RoundTripper) *PortraitLibrary {
	l := &PortraitLibrary{db: db, box: box, transport: transport}
	get := func(s string) string { return strings.TrimSpace(os.Getenv("ARK_PORTRAIT_" + s)) }
	team, project, provider := get("TEAM_ID"), get("PROJECT"), get("PROVIDER_ID")
	keys := portraitKeys{get("ACCESS_KEY_ID"), get("SECRET_ACCESS_KEY")}
	if team != "" && project != "" && provider != "" && keys.Access != "" && keys.Secret != "" {
		g := PortraitGrant{TeamID: team}
		if raw := get("GROUP_IDS"); raw != "" {
			for _, id := range strings.Split(raw, ",") {
				if strings.TrimSpace(id) == "" {
					return l
				}
				g.GroupIDs = append(g.GroupIDs, strings.TrimSpace(id))
			}
		}
		l.envKeys = keys
		l.fallback = l.directory(portraitConfig{Project: project, Provider: provider, Grants: []PortraitGrant{g}}, keys)
		l.fallback.environment = true
	}
	return l
}
func (l *PortraitLibrary) directory(c portraitConfig, k portraitKeys) *PortraitDirectory {
	return &PortraitDirectory{Project: c.Project, Provider: c.Provider, Grants: c.Grants, official: true, portraitCache: &portraitCache{read: arkPortraitReader(k.Access, k.Secret, l.transport)}}
}
func (l *PortraitLibrary) permitsProvider(p Provider) bool {
	if l == nil {
		return false
	}
	if l.db == nil {
		return l.fallback.permitsProvider(p)
	}
	return (&PortraitDirectory{official: true}).permitsProvider(p)
}
func (l *PortraitLibrary) keys(c portraitConfig) (portraitKeys, error) {
	if c.Encrypted == "" {
		return l.envKeys, nil
	}
	if l.box == nil {
		return portraitKeys{}, ErrPortraitConfig
	}
	data, err := l.box.Decrypt(c.Encrypted)
	var keys portraitKeys
	if err != nil || json.Unmarshal([]byte(data), &keys) != nil || keys.Access == "" || keys.Secret == "" {
		return portraitKeys{}, ErrPortraitConfig
	}
	return keys, nil
}

func (l *PortraitLibrary) load(ctx context.Context) (portraitConfig, []byte, error) {
	var c portraitConfig
	raw, err := l.db.GetConfigValue(ctx, PortraitConfigKey)
	if err != nil {
		return c, nil, ErrPortraitConfig
	}
	if len(raw) == 0 {
		c.Version = "initial"
		if d := l.fallback; d != nil {
			c.Project, c.Provider, c.Grants = d.Project, d.Provider, d.Grants
		}
		return c, nil, nil
	}
	if json.Unmarshal(raw, &c) != nil || c.Version == "" || c.Project != "" && (c.Provider == "" || c.Encrypted == "") {
		return c, nil, ErrPortraitConfig
	}
	return c, raw, nil
}
func (l *PortraitLibrary) Current(ctx context.Context) (*PortraitDirectory, error) {
	if l == nil {
		return nil, nil
	}
	if l.db == nil {
		return l.fallback, nil
	}
	_, d, err := l.state(ctx)
	return d, err
}
func (l *PortraitLibrary) state(ctx context.Context) (portraitConfig, *PortraitDirectory, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, raw, err := l.load(ctx)
	if err != nil {
		return c, nil, err
	}
	if raw == nil {
		return c, l.fallback, nil
	}
	if c.Version == l.saved.Version {
		return c, l.current, nil
	}
	var d *PortraitDirectory
	if c.Project != "" {
		keys, e := l.keys(c)
		if e != nil {
			return c, nil, e
		}
		d = l.directory(c, keys)
		// 仅授权变化时复用同源快照，每次生成仍按最新授权过滤。
		if l.current != nil && c.Encrypted == l.saved.Encrypted && c.Provider == l.saved.Provider && c.Project == l.saved.Project {
			d.portraitCache = l.current.portraitCache
		}
	}
	l.current, l.saved = d, c
	return c, d, nil
}
func (l *PortraitLibrary) IsCurrent(ctx context.Context, d *PortraitDirectory) bool {
	now, err := l.Current(ctx)
	return err == nil && now == d
}
func (l *PortraitLibrary) run(ctx context.Context) {
	ticker := time.NewTicker(PortraitSyncInterval)
	defer ticker.Stop()
	for {
		if d, err := l.Current(ctx); err == nil && d != nil {
			_ = d.Sync(ctx, false)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type PortraitModelOption struct {
	PortraitOption
	Provider string `json:"providerId"`
}
type PortraitSettings struct {
	PortraitSnapshot
	Version     string                `json:"version"`
	Project     string                `json:"project"`
	Provider    string                `json:"providerId"`
	Configured  bool                  `json:"configured"`
	Environment bool                  `json:"environment"`
	CanSave     bool                  `json:"canSave"`
	Teams       []PortraitOption      `json:"teams"`
	Providers   []PortraitOption      `json:"providers"`
	Models      []PortraitModelOption `json:"models"`
	Grants      []PortraitGrant       `json:"grants"`
}

func (l *PortraitLibrary) options(ctx context.Context) (PortraitSettings, error) {
	s := PortraitSettings{Teams: []PortraitOption{}, Providers: []PortraitOption{}, Models: []PortraitModelOption{}, Grants: []PortraitGrant{}, CanSave: l.box != nil}
	teams, err := l.db.ListTeams(ctx)
	if err != nil {
		return s, ErrPortraitConfig
	}
	for _, v := range teams {
		if v.Team.DisabledAt == nil {
			s.Teams = append(s.Teams, PortraitOption{v.Team.ID, v.Team.Name})
		}
	}
	providers, err := l.db.ListUpstreamProviders(ctx, false)
	if err != nil {
		return s, ErrPortraitConfig
	}
	for _, v := range providers {
		if v.Enabled && v.APIKeyCiphertext != "" && (&PortraitDirectory{official: true}).permitsProvider(Provider{BaseURL: v.BaseURL}) {
			s.Providers = append(s.Providers, PortraitOption{v.ID, v.Name})
		}
	}
	models, err := (Repository{Store: l.db}).Models(ctx)
	if err != nil {
		return s, ErrPortraitConfig
	}
	for _, m := range models {
		if PortraitModel(m) && hasOption(s.Providers, m.ProviderID) {
			name := m.DisplayName
			if name == "" {
				name = m.Name
			}
			s.Models = append(s.Models, PortraitModelOption{PortraitOption{m.ID, name}, m.ProviderID})
		}
	}
	return s, nil
}
func hasOption(opts []PortraitOption, id string) bool {
	return slices.ContainsFunc(opts, func(v PortraitOption) bool { return v.ID == id })
}

func (l *PortraitLibrary) Settings(ctx context.Context) (PortraitSettings, error) {
	s, err := l.options(ctx)
	if err != nil {
		return s, err
	}
	c, d, err := l.state(ctx)
	if err != nil {
		return s, err
	}
	s.Version, s.Project, s.Provider = c.Version, c.Project, c.Provider
	s.Configured = d != nil
	s.Environment = d != nil && d.environment
	s.PortraitSnapshot = d.Snapshot()
	for _, g := range c.Grants {
		if s.Environment {
			g.ModelIDs = []string{}
			for _, m := range s.Models {
				if m.Provider == c.Provider {
					g.ModelIDs = append(g.ModelIDs, m.ID)
				}
			}
			if len(g.GroupIDs) == 0 {
				g.GroupIDs = []string{}
				for _, v := range s.Groups {
					g.GroupIDs = append(g.GroupIDs, v.ID)
				}
			}
		}
		s.Grants = append(s.Grants, g)
	}
	return s, nil
}
func validPortraitValue(v string) bool {
	return len(v) > 0 && len(v) <= 1024 && strings.IndexFunc(v, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < 0
}
func (l *PortraitLibrary) prepare(ctx context.Context, in PortraitDraft) (portraitConfig, []byte, portraitKeys, error) {
	c, raw, err := l.load(ctx)
	var k portraitKeys
	if err != nil {
		return c, raw, k, err
	}
	if c.Version != in.Version {
		return c, raw, k, ErrConflict
	}
	if !validPortraitValue(in.Project) || len(in.Project) > 128 {
		return c, raw, k, ErrInvalid
	}
	if in.Access == "" && in.Secret == "" && c.Project != "" {
		k, err = l.keys(c)
		if err != nil {
			return c, raw, k, err
		}
	} else {
		k = portraitKeys{in.Access, in.Secret}
	}
	if !validPortraitValue(k.Access) || !validPortraitValue(k.Secret) {
		return c, raw, k, ErrInvalid
	}
	return c, raw, k, nil
}
func (l *PortraitLibrary) Test(ctx context.Context, in PortraitDraft) (PortraitSnapshot, error) {
	_, _, k, err := l.prepare(ctx, in)
	if err != nil {
		return PortraitSnapshot{}, err
	}
	d := l.directory(portraitConfig{Project: in.Project}, k)
	if err := d.Sync(ctx, true); err != nil {
		return PortraitSnapshot{}, err
	}
	return d.Snapshot(), nil
}
func (l *PortraitLibrary) save(ctx context.Context, raw []byte, c portraitConfig) error {
	c.Version = uuid.NewString()
	next, _ := json.Marshal(c)
	ok, err := l.db.CompareAndSwapConfigValue(ctx, PortraitConfigKey, raw, next)
	if err != nil {
		return ErrPortraitConfig
	}
	if !ok {
		return ErrConflict
	}
	return nil
}
func (l *PortraitLibrary) Disconnect(ctx context.Context, version string) error {
	c, raw, err := l.load(ctx)
	if err != nil {
		return err
	}
	if c.Version != version {
		return ErrConflict
	}
	return l.save(ctx, raw, portraitConfig{})
}
func subset(values, allowed []string) bool {
	for _, v := range values {
		if !slices.Contains(allowed, v) {
			return false
		}
	}
	return true
}
func grantsReduced(before, after []PortraitGrant) bool {
	for _, g := range after {
		if !slices.ContainsFunc(before, func(b PortraitGrant) bool {
			return b.TeamID == g.TeamID && subset(g.GroupIDs, b.GroupIDs) && subset(g.ModelIDs, b.ModelIDs)
		}) {
			return false
		}
	}
	return true
}
func (l *PortraitLibrary) Save(ctx context.Context, in PortraitDraft) error {
	c, raw, k, err := l.prepare(ctx, in)
	if err != nil {
		return err
	}
	if l.box == nil {
		return ErrPortraitConfig
	}
	if in.Grants == nil || len(in.Grants) > 1000 || in.Provider == "" {
		return ErrInvalid
	}
	changed := c.Project != in.Project || c.Provider != in.Provider || in.Access != ""
	if changed && len(in.Grants) > 0 {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for _, g := range in.Grants {
		if seen[g.TeamID] || g.TeamID == "" || len(g.GroupIDs) == 0 || len(g.ModelIDs) == 0 {
			return ErrInvalid
		}
		seen[g.TeamID] = true
	}
	reduced := !changed && (len(in.Grants) == 0 || raw != nil && grantsReduced(c.Grants, in.Grants))
	if !reduced {
		opts, e := l.options(ctx)
		if e != nil {
			return e
		}
		if !hasOption(opts.Providers, in.Provider) {
			return ErrInvalid
		}
		if len(in.Grants) > 0 {
			d, e := l.Current(ctx)
			if e != nil || d == nil || d.Project != in.Project || d.Provider != in.Provider {
				return ErrConflict
			}
			if d.Sync(ctx, false) != nil {
				return ErrPortrait
			}
			snap := d.Snapshot()
			for _, g := range in.Grants {
				if !hasOption(opts.Teams, g.TeamID) {
					return ErrInvalid
				}
				policy, e := l.db.GetTeamPolicy(ctx, g.TeamID)
				if e != nil {
					return ErrPortraitConfig
				}
				for _, id := range g.ModelIDs {
					if !slices.ContainsFunc(opts.Models, func(m PortraitModelOption) bool { return m.ID == id && m.Provider == in.Provider }) || !store.TeamModelAllowed(policy, id) {
						return ErrInvalid
					}
				}
				for _, id := range g.GroupIDs {
					if !hasOption(snap.Groups, id) {
						return ErrInvalid
					}
				}
			}
		}
	}
	if changed || c.Encrypted == "" {
		data, _ := json.Marshal(k)
		c.Encrypted, err = l.box.Encrypt(string(data))
		if err != nil {
			return ErrPortraitConfig
		}
	}
	c.Project, c.Provider, c.Grants = in.Project, in.Provider, in.Grants
	return l.save(ctx, raw, c)
}
