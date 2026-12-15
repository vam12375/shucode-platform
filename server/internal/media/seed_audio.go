package media

import (
	"context"
	"regexp"
	"sync"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

const SeedAudioMaxDurationMS = 360000

// 仅接受公开预置音色标识。协议与用途由服务端构造，不接受供应商文件句柄或任意地址。
var presetSpeakerID = regexp.MustCompile(`^[a-z]{2}_[A-Za-z0-9_-]{1,120}$`)

type SeedAudioConfig struct {
	SampleRate   *int     `json:"sampleRate,omitempty"`
	SpeechRate   int      `json:"speechRate,omitempty"`
	LoudnessRate int      `json:"loudnessRate,omitempty"`
	PitchRate    int      `json:"pitchRate,omitempty"`
	SpeakerIDs   []string `json:"speakerIds,omitempty"`
}

func (c SeedAudioConfig) valid() bool {
	if c.SpeechRate < -50 || c.SpeechRate > 100 || c.LoudnessRate < -50 || c.LoudnessRate > 100 || c.PitchRate < -12 || c.PitchRate > 12 || len(c.SpeakerIDs) > 6 {
		return false
	}
	if c.SampleRate != nil {
		switch *c.SampleRate {
		case 8000, 16000, 24000, 32000, 44100, 48000:
		default:
			return false
		}
	}
	for _, id := range c.SpeakerIDs {
		if !presetSpeakerID.MatchString(id) {
			return false
		}
	}
	return true
}

type AudioParameters struct {
	OperationID  string          `json:"operationId"`
	ModelID      string          `json:"modelId"`
	PromptSHA256 string          `json:"promptSha256"`
	AudioConfig  SeedAudioConfig `json:"audioConfig,omitempty"`
}

func (s *Service) audioModel(ctx context.Context, policy *store.TeamPolicyRecord) (*Model, error) {
	config, err := s.BatchAudio(ctx)
	if err != nil || config == nil || !store.TeamModelAllowed(policy, config.ID) {
		return nil, err
	}
	model := config.model()
	if _, err := s.Provider(ctx, model); err != nil {
		return nil, nil
	}
	return &model, nil
}

func (s *Service) AudioModel(ctx context.Context, team string) (*Model, error) {
	policy, err := s.Repo.Store.GetTeamPolicy(ctx, team)
	if err != nil {
		return nil, err
	}
	return s.audioModel(ctx, policy)
}

func (s *Service) QuoteAudio(ctx context.Context, team string, r AudioParameters) (BatchQuote, error) {
	params := BatchParameters{OperationID: r.OperationID, Kind: "audio", ModelID: r.ModelID, Resolution: "wav", PromptSHA256: r.PromptSHA256, ReferenceSHA256: []string{}}
	q, _, err := s.quotedModel(ctx, team, params, &r.AudioConfig)
	return q, err
}

func (s *Service) GetAudio(ctx context.Context, team, user, operation string) (*Project, error) {
	return s.getQuotedGeneration(ctx, team, user, operation, "audio")
}

func (s *Service) CreateAudio(ctx context.Context, team, user, device string, q BatchQuote, prompt string) (*Project, error) {
	if q.AudioConfig == nil || q.Params.Kind != "audio" || q.Params.Duration != 0 || !q.AudioConfig.valid() {
		return nil, ErrInvalid
	}
	return s.createQuotedGeneration(ctx, team, user, device, "audio", q, prompt, nil)
}

func seedAudioBody(p *Project, shot Shot, m Model) map[string]any {
	content := []map[string]any{{"type": "text", "text": shot.Plan.Prompt}}
	body := map[string]any{"model": m.UpstreamModel, "output_format": "wav"}
	if c := p.Agent.AudioConfig; c != nil {
		for _, id := range c.SpeakerIDs {
			content = append(content, map[string]any{"type": "audio_url", "role": "reference_audio", "audio_url": map[string]string{"url": "speaker://" + id}})
		}
		if c.SpeechRate != 0 || c.LoudnessRate != 0 || c.PitchRate != 0 || c.SampleRate != nil {
			tuning := map[string]int{"speech_rate": c.SpeechRate, "loudness_rate": c.LoudnessRate, "pitch_rate": c.PitchRate}
			if c.SampleRate != nil {
				tuning["sample_rate"] = *c.SampleRate
			}
			body["audio_config"] = tuning
		}
	}
	body["content"] = content
	return body
}

type audioWorkers struct {
	sync.WaitGroup
	slots chan struct{}
}

func newAudioWorkers() *audioWorkers {
	return &audioWorkers{slots: make(chan struct{}, 5)}
}

func (w *audioWorkers) tryStart(run func()) bool {
	select {
	case w.slots <- struct{}{}:
		w.Go(func() {
			defer func() { <-w.slots }()
			run()
		})
		return true
	default:
		return false
	}
}

func (p *Project) needsAudioIO(now time.Time) bool {
	if !p.isQuotedGeneration() || p.Agent.Kind != "audio" || len(p.Shots) != 1 ||
		(p.Status != "queued" && p.Status != "running") || p.LeaseOwner != "" && p.LeaseUntil.After(now) {
		return false
	}
	return p.Shots[0].Status == "pending" || p.Shots[0].Status == "audio_generated"
}
