package media

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 先识别真实文件头再按媒体类型限额，扩展名和客户端MIME都不构成上传授权。
func (s *Service) UploadCanvasMedia(ctx context.Context, team, name, product string, reader io.Reader) (Asset, error) {
	return s.UploadCanvasMediaForUser(ctx, team, name, product, reader, AssetActor{})
}
func (s *Service) UploadCanvasMediaForUser(ctx context.Context, team, name, product string, reader io.Reader, actor AssetActor) (Asset, error) {
	file, err := StageUpload(s.Blobs.Root, reader, 50<<20)
	if err != nil {
		return Asset{}, err
	}
	defer file.Remove()
	return s.UploadCanvasFileForUser(ctx, team, name, product, file, actor, false)
}

func (s *Service) UploadExtendedCanvasMediaForUser(ctx context.Context, team, name, product string, reader io.Reader, actor AssetActor) (Asset, error) {
	file, err := StageUpload(s.Blobs.Root, reader, MaxTokonHappyWanVideoBytes)
	if err != nil {
		return Asset{}, err
	}
	defer file.Remove()
	return s.UploadCanvasFileForUser(ctx, team, name, product, file, actor, true)
}

func (s *Service) UploadCanvasFileForUser(ctx context.Context, team, name, product string, file *StagedUpload, actor AssetActor, extended bool) (Asset, error) {
	videoLimit, maximumSeconds := int64(50<<20), float64(maxCanvasReferenceSeconds)
	if extended {
		videoLimit, maximumSeconds = MaxTokonHappyWanVideoBytes, tokonHappyWanMaxDuration
	}
	head := file.head
	mime := http.DetectContentType(head)
	mime = seedreamReferenceMime(head, mime)
	kind := "image"
	limit := int64(30 << 20)
	switch {
	case strings.HasPrefix(mime, "image/") && seedreamImageMime(mime):
	case mime == "video/mp4" || isQuickTimeHeader(head):
		if mime != "video/mp4" {
			mime = "video/quicktime"
		}
		kind = "video"
		limit = videoLimit
	case isWAVHeader(head):
		kind = "audio"
		mime = "audio/wav"
		limit = MaxCanvasAudioBytes
	case mime == "audio/mpeg" || len(head) >= 3 && string(head[:3]) == "ID3" || len(head) >= 3 && head[0] == 0xff && head[1]&0xe0 == 0xe0 && head[1]&0x06 == 0x02 && head[2]&0x0c != 0x0c:
		kind = "audio"
		mime = "audio/mpeg"
		limit = MaxCanvasAudioBytes
	default:
		return Asset{}, fmt.Errorf("canvas_reference_format_invalid")
	}
	id, err := s.Blobs.PublishUpload(team, file, limit)
	if err != nil {
		return Asset{}, err
	}
	path := s.Blobs.Path(team, id)
	saved := false
	defer func() {
		if !saved {
			_ = os.Remove(path)
		}
	}()
	a := Asset{ID: id, Name: filepath.Base(strings.ReplaceAll(name, "\\", "/")), Product: product, Kind: kind, Mime: mime, Size: file.Size(), Checksum: file.SHA256(), CreatedAt: time.Now().UTC()}
	if kind != "image" {
		probe := s.ReferenceProbe
		if probe == nil {
			if kind == "audio" {
				probe = ProbeReferenceAudio
			} else {
				probe = ProbeReference
			}
		}
		metadata, e := probe(ctx, path)
		// 上传未选择模型，先容纳已接入型号的最大参考时长；生成准入再按冻结型号限制总时长。
		if e != nil || !finitePositive(metadata.DurationSeconds) || metadata.DurationSeconds < 2 || metadata.DurationSeconds > maximumSeconds {
			return Asset{}, fmt.Errorf("canvas_reference_duration_limit")
		}
		if kind == "video" && (metadata.Width <= 0 || metadata.Height <= 0 || metadata.Width > 16384 || metadata.Height > 16384) {
			return Asset{}, fmt.Errorf("canvas_reference_asset_invalid")
		}
		a.DurationSeconds = metadata.DurationSeconds
		if kind == "video" {
			a.Width = metadata.Width
			a.Height = metadata.Height
		}
	}
	if err = s.Repo.addOwnedAsset(ctx, team, a, actor); err != nil {
		return Asset{}, err
	}
	saved = true
	a = s.Blobs.WithPreviewURL(team, a)
	return (assetRecord{Asset: a, UploaderID: actor.UserID, UploaderName: actor.Name}).public(actor), nil
}

// Go的通用MIME探测不识别QuickTime；仅容器头还不足够，后续ffprobe必须确认真实视频流。
func isQuickTimeHeader(head []byte) bool {
	if len(head) < 12 {
		return false
	}
	size := binary.BigEndian.Uint32(head[:4])
	if size < 8 {
		return false
	}
	switch string(head[4:8]) {
	case "ftyp":
		return string(head[8:12]) == "qt  "
	case "moov", "wide", "mdat":
		return true
	default:
		return false
	}
}
