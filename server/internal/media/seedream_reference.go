package media

import (
	"bufio"
	"context"
	"crypto/hmac"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	seedreamRecipe     = "seedream-v1"
	seedreamVariant    = seedreamRecipe + ".webp"
	seedreamLargeImage = 1 << 20
	seedreamLifetime   = 24 * time.Hour
)

var seedreamEncodeSlot = make(chan struct{}, 1)
var errSeedreamReference = errors.New("seedream_reference_prepare_failed")

func seedreamImageExtension(mime string) string {
	switch mime {
	case "image/jpeg":
		return ".jpg"
	case "image/png", "image/webp", "image/gif", "image/bmp", "image/tiff", "image/heic", "image/heif":
		return "." + strings.TrimPrefix(mime, "image/")
	}
	return ""
}

// 旧实现把无后缀的大原件直接交给模型拉取。按快照顺序在准入前准备好引用，避免上游下载时再等转码。
func (s *Service) imageReferenceURLs(ctx context.Context, team string, m Model, ids []string, layers bool) ([]string, error) {
	refs := make([]string, len(ids))
	if !pricedSeedreamImage(m) && !nanoBanana3(m) || len(ids) == 0 {
		for i, id := range ids {
			refs[i] = s.Blobs.URL(team, id)
		}
		return refs, nil
	}
	assets, err := s.Repo.Assets(ctx, team)
	if err != nil {
		return nil, err
	}
	for i, id := range ids {
		index := slices.IndexFunc(assets, func(a Asset) bool { return a.ID == id })
		if index < 0 {
			return nil, ErrAssetNotFound
		}
		if nanoBanana3(m) {
			if err := s.validateBananaReference(ctx, team, m, assets[index]); err != nil {
				return nil, err
			}
			refs[i] = s.Blobs.signedSeedreamReference(team, assets[index], "original"+seedreamImageExtension(assets[index].Mime), time.Now())
			continue
		}
		refs[i], err = s.Blobs.PrepareSeedreamReference(ctx, team, assets[index], layers)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.Join(errSeedreamReference, err)
		}
	}
	return refs, nil
}

func seedreamReferencePath(team, id, file string) string {
	return "/api/v1/media/blobs/" + team + "/" + id + "/" + file
}

func seedreamVersion(a Asset) string {
	if a.Checksum == "" {
		return a.ID
	}
	return a.Checksum
}

func seedreamIDs(team, id string) bool {
	t, err := uuid.Parse(team)
	a, assetErr := uuid.Parse(id)
	return err == nil && assetErr == nil && t.String() == team && a.String() == id
}

func (b Blobs) seedreamSource(team string, a Asset) (string, error) {
	if !seedreamIDs(team, a.ID) || a.Internal || a.Kind != "image" || !seedreamImageMime(a.Mime) ||
		a.Size <= 0 || a.Size > 30<<20 || (a.Checksum != "" && !validSourceChecksum(a.Checksum)) {
		return "", ErrInvalid
	}
	source := b.Path(team, a.ID)
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || info.Size() != a.Size {
		return "", ErrAssetNotFound
	}
	return source, nil
}

func (b Blobs) seedreamCachePath(team string, a Asset) string {
	return filepath.Join(b.Root, ".previews", seedreamRecipe, team, a.ID+"-"+seedreamVersion(a)+".webp")
}

func (b Blobs) PrepareSeedreamReference(ctx context.Context, team string, a Asset, layers bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	source, err := b.seedreamSource(team, a)
	if err != nil {
		return "", err
	}
	format, err := seedreamSourceFormat(source, a, layers)
	if err != nil {
		return "", err
	}
	// 图层拆分依赖像素坐标，动图不能只取第一帧。保留原件时同样使用按文件头确认的后缀。
	file := "original" + seedreamImageExtension(a.Mime)
	if format != "" {
		size, err := prepareSeedreamWebP(ctx, source, b.seedreamCachePath(team, a), format)
		if err != nil {
			return "", err
		}
		if size < a.Size {
			file = seedreamVariant
		}
	}
	return b.signedSeedreamReference(team, a, file, time.Now()), nil
}

func (b Blobs) signedSeedreamReference(team string, a Asset, file string, now time.Time) string {
	path := seedreamReferencePath(team, a.ID, file)
	version := seedreamVersion(a)
	// 秒级签名会让相邻任务的同一张图反复回源。只在原有缓存窗口内复用，绝不延长授权。
	expires := strconv.FormatInt(now.Truncate(5*time.Minute).Add(seedreamLifetime).Unix(), 10)
	signature := b.signature("seedream:"+path, version, expires)
	return b.Origin + path + "?" + url.Values{"v": {version}, "expires": {expires}, "signature": {signature}}.Encode()
}

func (b Blobs) VerifySeedreamReference(team, id, file, version, expires, signature string) bool {
	t, err := strconv.ParseInt(expires, 10, 64)
	now := time.Now()
	if err != nil || t <= now.Unix() || t > now.Add(seedreamLifetime).Unix() || !seedreamIDs(team, id) {
		return false
	}
	path := seedreamReferencePath(team, id, file)
	return hmac.Equal([]byte(signature), []byte(b.signature("seedream:"+path, version, expires)))
}

// 回源只读已发布文件。缓存不能代替原件，也不能把派生图的签名用于下载原件。
func (b Blobs) SeedreamReferenceFile(team string, a Asset, file, version string) (string, string, error) {
	if version != seedreamVersion(a) {
		return "", "", ErrInvalid
	}
	source, err := b.seedreamSource(team, a)
	if err != nil {
		return "", "", err
	}
	switch file {
	case "original" + seedreamImageExtension(a.Mime):
		return source, a.Mime, nil
	case seedreamVariant:
		path := b.seedreamCachePath(team, a)
		if size := seedreamWebPSize(path); size > 0 && size < a.Size {
			return path, "image/webp", nil
		}
	}
	return "", "", ErrAssetNotFound
}

// 固定输入解码器。扩展名由原件字节决定，不能从上传文件名、预览 URL 或模型输出选项猜测。
func seedreamSourceFormat(source string, a Asset, layers bool) (string, error) {
	f, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	head, _ := r.Peek(512)
	if seedreamReferenceMime(head, http.DetectContentType(head)) != a.Mime {
		return "", ErrInvalid
	}
	if layers || a.Size <= seedreamLargeImage {
		return "", nil
	}
	switch a.Mime {
	case "image/jpeg":
		return "jpeg_pipe", nil
	case "image/bmp":
		return "bmp_pipe", nil
	case "image/webp":
		if len(head) >= 21 && !(string(head[12:16]) == "VP8X" && head[20]&2 != 0) {
			return "webp_pipe", nil
		}
	case "image/png":
		// APNG 必须在首个 IDAT 之前声明 acTL。跳过非图像块，避免将动图压成单帧。
		if _, err := r.Discard(8); err != nil {
			return "", ErrInvalid
		}
		var chunk [8]byte
		for {
			if _, err := io.ReadFull(r, chunk[:]); err != nil {
				return "", ErrInvalid
			}
			switch string(chunk[4:]) {
			case "acTL":
				return "", nil
			case "IDAT":
				return "png_pipe", nil
			}
			if _, err := r.Discard(int(binary.BigEndian.Uint32(chunk[:4])) + 4); err != nil {
				return "", ErrInvalid
			}
		}
	}
	return "", nil
}

func seedreamWebPSize(path string) int64 {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 32 || info.Size() > 30<<20 {
		return 0
	}
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	var head [16]byte
	if _, err := io.ReadFull(f, head[:]); err != nil || http.DetectContentType(head[:]) != "image/webp" ||
		int64(binary.LittleEndian.Uint32(head[4:8]))+8 != info.Size() {
		return 0
	}
	return info.Size()
}

func prepareSeedreamWebP(ctx context.Context, source, path, format string) (int64, error) {
	if size := seedreamWebPSize(path); size > 0 {
		return size, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	select {
	case seedreamEncodeSlot <- struct{}{}:
		defer func() { <-seedreamEncodeSlot }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	if size := seedreamWebPSize(path); size > 0 {
		return size, nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(dir, ".reference-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	var size int64
	// 直接缩到 2K 会抹掉细字。先尝试保留 3K 以内的像素，仍超出体积目标时始终从原件重采样。
	for _, spec := range []struct{ edge, quality int }{{3072, 90}, {2048, 86}, {1536, 82}} {
		scale := fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:flags=lanczos,format=bgra", spec.edge, spec.edge)
		cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
			"-protocol_whitelist", "file,pipe", "-threads", "1", "-filter_threads", "1", "-max_pixels", "36000000",
			"-f", format, "-i", source, "-map", "0:v:0", "-frames:v", "1", "-an", "-map_metadata", "-1",
			"-vf", scale, "-c:v", "libwebp", "-quality", strconv.Itoa(spec.quality), "-threads", "1", "-f", "webp", tmp.Name())
		if err := cmd.Run(); err != nil {
			return 0, err
		}
		size = seedreamWebPSize(tmp.Name())
		if size == 0 {
			return 0, errors.New("invalid_seedream_reference")
		}
		if size <= seedreamLargeImage {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	// 同目录原子发布，其他 worker 和 HEAD/GET 只能看到完整副本。
	return size, os.Rename(tmp.Name(), path)
}
