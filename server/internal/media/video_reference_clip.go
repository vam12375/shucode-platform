package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

type videoReferenceSource struct {
	Asset        Asset
	StartSeconds float64
	EndSeconds   float64
	Checksum     string
}

func (s *Service) resolveVideoReference(ctx context.Context, team, assetID string, start, end *float64, maxDuration int) (videoReferenceSource, error) {
	if assetID == "" || (start == nil) != (end == nil) {
		return videoReferenceSource{}, ErrInvalid
	}
	source, err := s.Repo.AssetByID(ctx, team, assetID, false)
	if err != nil {
		return videoReferenceSource{}, err
	}
	if source == nil || source.ID != assetID || source.Kind != "video" || source.Internal {
		return videoReferenceSource{}, fmt.Errorf("reference_asset_not_found")
	}
	if _, err = uuid.Parse(source.ID); err != nil {
		return videoReferenceSource{}, ErrInvalid
	}
	path := s.Blobs.Path(team, source.ID)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || (source.Size > 0 && info.Size() != source.Size) || info.Size() > MaxVideo {
		return videoReferenceSource{}, fmt.Errorf("reference_asset_not_ready")
	}
	probe := s.ReferenceProbe
	if probe == nil {
		probe = ProbeReference
	}
	metadata, err := probe(ctx, path)
	if err != nil || !finitePositive(metadata.DurationSeconds) || metadata.DurationSeconds > MaxReferenceSeconds {
		return videoReferenceSource{}, fmt.Errorf("reference_asset_not_ready")
	}
	checksum, err := checksumFile(path)
	if err != nil {
		return videoReferenceSource{}, fmt.Errorf("reference_asset_not_ready")
	}
	if source.Checksum != "" && source.Checksum != checksum {
		return videoReferenceSource{}, fmt.Errorf("video_source_changed")
	}
	if source.DurationSeconds > 0 && math.Abs(source.DurationSeconds-metadata.DurationSeconds) > .05 {
		return videoReferenceSource{}, fmt.Errorf("video_source_changed")
	}
	clipStart, clipEnd := 0.0, metadata.DurationSeconds
	if start != nil {
		clipStart, clipEnd = *start, *end
	}
	if math.IsNaN(clipStart) || math.IsInf(clipStart, 0) || math.IsNaN(clipEnd) || math.IsInf(clipEnd, 0) || clipStart < 0 || clipEnd <= clipStart || clipEnd > metadata.DurationSeconds+.001 {
		return videoReferenceSource{}, ErrInvalid
	}
	if maxDuration < MinReferenceClipSeconds || clipEnd-clipStart < float64(MinReferenceClipSeconds)-.001 || clipEnd-clipStart > float64(maxDuration)+.001 {
		return videoReferenceSource{}, fmt.Errorf("video_reference_duration_unsupported")
	}
	source.DurationSeconds = metadata.DurationSeconds
	source.Checksum = checksum
	return videoReferenceSource{Asset: *source, StartSeconds: clipStart, EndSeconds: clipEnd, Checksum: checksum}, nil
}

func checksumFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func clipIdentity(team, sourceID, sourceChecksum string, start, end float64, clipChecksum string) string {
	name := fmt.Sprintf("mendao-reference-clip:v1:%s:%s:%s:%s:%s:%s", team, sourceID, sourceChecksum,
		strconv.FormatFloat(start, 'f', 9, 64), strconv.FormatFloat(end, 'f', 9, 64), clipChecksum)
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(name)).String()
}

func (s *Service) UploadReferenceClip(ctx context.Context, team, sourceID, sourceChecksum string, start, end float64, reader io.Reader) (Asset, error) {
	return s.uploadReferenceSegment(ctx, team, sourceID, sourceChecksum, start, end, "video", reader)
}

func (s *Service) uploadReferenceSegment(ctx context.Context, team, sourceID, sourceChecksum string, start, end float64, kind string, reader io.Reader) (Asset, error) {
	prefix, limit := "video_reference_clip", int64(MaxVideo)
	if kind == "audio" {
		prefix, limit = "video_reference_audio", MaxAudio
	}
	pattern := ".reference-clip-upload-*"
	if kind == "audio" {
		pattern = ".reference-audio-upload-*"
	}
	file, err := stageUpload(s.Blobs.Root, pattern, reader, limit)
	if err != nil {
		if errors.Is(err, ErrUploadSize) {
			return Asset{}, fmt.Errorf("%s_size_limit", prefix)
		}
		return Asset{}, fmt.Errorf("%s_store_failed", prefix)
	}
	defer file.Remove()
	return s.UploadReferenceSegment(ctx, team, sourceID, sourceChecksum, start, end, kind, file)
}

func (s *Service) UploadReferenceSegment(ctx context.Context, team, sourceID, sourceChecksum string, start, end float64, kind string, file *StagedUpload) (Asset, error) {
	if !validSourceChecksum(sourceChecksum) || !finitePositive(end-start) {
		return Asset{}, ErrInvalid
	}
	source, err := s.resolveVideoReference(ctx, team, sourceID, &start, &end, MaxReferenceSeconds)
	if err != nil {
		return Asset{}, err
	}
	if source.Checksum != sourceChecksum {
		return Asset{}, fmt.Errorf("video_source_changed")
	}
	if err = ctx.Err(); err != nil {
		return Asset{}, err
	}
	prefix, limit, probe := "video_reference_clip", int64(MaxVideo), s.ReferenceProbe
	asset := Asset{Kind: kind, Size: file.Size(), CreatedAt: time.Now().UTC(), Checksum: file.SHA256(), Internal: true}
	switch kind {
	case "audio":
		prefix, limit = "video_reference_audio", MaxAudio
		if !isWAVHeader(file.head) {
			return Asset{}, fmt.Errorf("video_reference_audio_invalid")
		}
		// WAV 参考音频没有视频流，不能复用视频探针。
		if probe == nil {
			probe = ProbeReferenceAudio
		}
		asset.Name, asset.Mime = "reference-audio.wav", "audio/wav"
		asset.ID = audioClipIdentity(team, sourceID, sourceChecksum, start, end, asset.Checksum)
	case "video":
		if file.MIME() != "video/mp4" {
			return Asset{}, fmt.Errorf("video_reference_clip_invalid")
		}
		if probe == nil {
			probe = ProbeReference
		}
		asset.Name, asset.Mime = "reference-clip.mp4", "video/mp4"
		asset.ID = clipIdentity(team, sourceID, sourceChecksum, start, end, asset.Checksum)
	default:
		return Asset{}, ErrInvalid
	}
	if asset.Size <= 0 || asset.Size > limit {
		return Asset{}, fmt.Errorf("%s_size_limit", prefix)
	}
	metadata, err := probe(ctx, file.Path())
	if err != nil || !finitePositive(metadata.DurationSeconds) || metadata.DurationSeconds > MaxReferenceSeconds || math.Abs(metadata.DurationSeconds-(end-start)) > .1 {
		return Asset{}, fmt.Errorf("%s_invalid", prefix)
	}
	asset.DurationSeconds = metadata.DurationSeconds
	if kind == "video" {
		if metadata.Width < 1 || metadata.Height < 1 || metadata.Width > 16384 || metadata.Height > 16384 {
			return Asset{}, fmt.Errorf("video_reference_clip_invalid")
		}
		asset.Width, asset.Height = metadata.Width, metadata.Height
	}
	if err := ctx.Err(); err != nil {
		return Asset{}, err
	}
	// 身份包含来源、时间窗及实际字节摘要。仅在重放或并发竞争时读取已存在的胜者，绝不覆盖其他请求已登记的内容。
	if err := s.Blobs.linkUpload(team, asset.ID, file, limit); err != nil {
		if !os.IsExist(err) {
			return Asset{}, fmt.Errorf("%s_store_failed", prefix)
		}
		finalPath := s.Blobs.Path(team, asset.ID)
		info, err := os.Lstat(finalPath)
		if err != nil || !info.Mode().IsRegular() || info.Size() != asset.Size {
			return Asset{}, ErrConflict
		}
		checksum, err := checksumFile(finalPath)
		if err != nil || checksum != asset.Checksum {
			return Asset{}, ErrConflict
		}
	}
	if err = s.Repo.AddInternalAssetIfSame(ctx, team, asset); err != nil {
		return Asset{}, err
	}
	asset.URL = s.Blobs.URL(team, asset.ID)
	return asset, nil
}

func (s *Service) validateUploadedReferenceClip(ctx context.Context, team string, source videoReferenceSource, clipID string) (Asset, error) {
	if _, err := uuid.Parse(clipID); err != nil {
		return Asset{}, ErrInvalid
	}
	clip, err := s.Repo.AssetByID(ctx, team, clipID, false)
	if err != nil {
		return Asset{}, err
	}
	if clip == nil || clip.ID != clipID || !clip.Internal || clip.Kind != "video" || clip.Mime != "video/mp4" || !validSourceChecksum(clip.Checksum) || clip.ID != clipIdentity(team, source.Asset.ID, source.Checksum, source.StartSeconds, source.EndSeconds, clip.Checksum) || !finitePositive(clip.DurationSeconds) || math.Abs(clip.DurationSeconds-(source.EndSeconds-source.StartSeconds)) > .1 {
		return Asset{}, fmt.Errorf("video_reference_clip_invalid")
	}
	path := s.Blobs.Path(team, clip.ID)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != clip.Size {
		return Asset{}, fmt.Errorf("video_reference_clip_invalid")
	}
	checksum, err := checksumFile(path)
	if err != nil || checksum != clip.Checksum {
		return Asset{}, fmt.Errorf("video_reference_clip_invalid")
	}
	clip.URL = s.Blobs.URL(team, clip.ID)
	return *clip, nil
}

func (s *Service) ensureVideoReferenceClip(ctx context.Context, p *Project, shot Shot, limit int) (Asset, error) {
	if p.Canvas == nil && (p.Brief.GenerationMode != "video_reference" || p.SourceAnalysis == nil || p.SourceChecksum == "" || p.SourceChecksum != p.SourceAnalysis.SourceChecksum) {
		return Asset{}, fmt.Errorf("video_reference_source_analysis_required")
	}
	var sourceID string
	var start, end *float64
	if p.Canvas != nil {
		if len(p.Canvas.VideoReferences) != 1 {
			return Asset{}, fmt.Errorf("video_reference_required")
		}
		ref := p.Canvas.VideoReferences[0]
		sourceID, start, end = ref.AssetID, ref.StartSeconds, ref.EndSeconds
	} else {
		sourceID = p.Brief.ReferenceAssetID
		start, end = &shot.Plan.SourceStart, &shot.Plan.SourceEnd
	}
	clipID := shot.ReferenceVideoAssetID
	if clipID == "" {
		clipID = shot.Plan.ReferenceVideoAssetID
	}
	if clipID == "" {
		return Asset{}, fmt.Errorf("video_reference_clip_required")
	}
	source, err := s.resolveVideoReference(ctx, p.TeamID, sourceID, start, end, limit)
	if err != nil {
		return Asset{}, err
	}
	if p.SourceChecksum != "" && source.Checksum != p.SourceChecksum {
		return Asset{}, fmt.Errorf("video_source_changed")
	}
	return s.validateUploadedReferenceClip(ctx, p.TeamID, source, clipID)
}

// internalAssetKinds 限定平台自建、经 Host 上传并校验的片段类型。
// 参考音频与参考视频走同一存储，但不允许其他 kind 混入内部资产。
var internalAssetKinds = map[string]bool{"video": true, "audio": true}

// AddInternalAssetIfSame lets concurrent byte-identical retries share one metadata row.
func (r Repository) AddInternalAssetIfSame(ctx context.Context, team string, asset Asset) error {
	if !asset.Internal || asset.ID == "" || !internalAssetKinds[asset.Kind] || !validSourceChecksum(asset.Checksum) || asset.Size <= 0 {
		return ErrInvalid
	}
	raw, err := json.Marshal(assetRecord{Asset: asset})
	if err != nil {
		return err
	}
	inserted, existingRaw, err := r.Store.InsertMediaAssetIfAbsent(ctx, team, asset.ID, raw, 10000)
	if errors.Is(err, store.ErrMediaAssetLimit) {
		return fmt.Errorf("asset_limit")
	}
	if err != nil {
		return err
	}
	if inserted {
		return nil
	}
	var existing assetRecord
	if err := json.Unmarshal(existingRaw, &existing); err != nil {
		return err
	}
	if !existing.Internal || existing.Kind != asset.Kind || existing.Mime != asset.Mime || existing.Size != asset.Size || existing.Checksum != asset.Checksum || math.Abs(existing.DurationSeconds-asset.DurationSeconds) > .001 || existing.Width != asset.Width || existing.Height != asset.Height {
		return ErrConflict
	}
	return nil
}
