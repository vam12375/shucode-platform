package media

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/google/uuid"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const MaxUpload = 20 << 20
const MaxVideo = 512 << 20

type Blobs struct {
	Root, Origin, SigningKey string
	Client                   *http.Client
}

func (b Blobs) Path(team, id string) string { return filepath.Join(b.Root, team, id) }
func (b Blobs) Put(team string, reader io.Reader, limit int64) (string, int64, error) {
	return b.PutWithID(team, uuid.NewString(), reader, limit)
}

// PutWithChecksum 边流式写盘边计算 SHA-256，避免落盘后再次全文件重读。
func (b Blobs) PutWithChecksum(team string, reader io.Reader, limit int64) (string, int64, string, error) {
	return b.PutWithIDAndChecksum(team, uuid.NewString(), reader, limit)
}

// PutWithID writes a blob under a caller-owned stable identity. A complete
// existing blob is reused so a worker crash after the media write cannot
// create a second final asset on the next lease.
func (b Blobs) PutWithID(team, id string, reader io.Reader, limit int64) (string, int64, error) {
	id, n, _, err := b.PutWithIDAndChecksum(team, id, reader, limit)
	return id, n, err
}

// PutWithIDAndChecksum 边流式落盘到持久目录临时文件边计算 SHA-256，
// 仅在并发 os.Link 竞争失败复用胜者文件时回退重算胜者字节摘要，消除常规路径的二次全盘重读。
func (b Blobs) PutWithIDAndChecksum(team, id string, reader io.Reader, limit int64) (string, int64, string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", 0, "", ErrInvalid
	}
	dir := filepath.Join(b.Root, team)
	if e := os.MkdirAll(dir, 0700); e != nil {
		return "", 0, "", e
	}
	if info, e := os.Stat(b.Path(team, id)); e == nil {
		if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
			return "", 0, "", fmt.Errorf("media_size_limit")
		}
		digest, err := checksumFile(b.Path(team, id))
		if err != nil {
			return "", 0, "", err
		}
		return id, info.Size(), digest, nil
	} else if !os.IsNotExist(e) {
		return "", 0, "", e
	}
	f, e := os.CreateTemp(dir, ".upload-*")
	if e != nil {
		return "", 0, "", e
	}
	defer os.Remove(f.Name())
	hasher := sha256.New()
	n, e := io.Copy(io.MultiWriter(f, hasher), io.LimitReader(reader, limit+1))
	closeErr := f.Close()
	if e != nil {
		return "", 0, "", e
	}
	if closeErr != nil {
		return "", 0, "", closeErr
	}
	if n == 0 || n > limit {
		return "", 0, "", fmt.Errorf("media_size_limit")
	}
	// 两个lease可能都在开头看到文件不存在；Rename会覆盖先交付者，必须使用原子no-replace发布。
	// 临时文件位于同目录，Link只在目标不存在时成功；输家复用胜者字节与大小，绝不回写稳定身份。
	if e = os.Link(f.Name(), b.Path(team, id)); e == nil {
		return id, n, hex.EncodeToString(hasher.Sum(nil)), nil
	}
	if !os.IsExist(e) {
		return "", 0, "", e
	}
	info, e := os.Stat(b.Path(team, id))
	if e != nil {
		return "", 0, "", e
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return "", 0, "", fmt.Errorf("media_size_limit")
	}
	digest, err := checksumFile(b.Path(team, id))
	if err != nil {
		return "", 0, "", err
	}
	return id, info.Size(), digest, nil
}
func (b Blobs) signature(team, id, expires string) string {
	m := hmac.New(sha256.New, []byte(b.SigningKey))
	m.Write([]byte(team + "/" + id + "/" + expires))
	return hex.EncodeToString(m.Sum(nil))
}
func (b Blobs) URL(team, id string) string {
	expires := strconv.FormatInt(time.Now().Add(24*time.Hour).Unix(), 10)
	return b.Origin + "/api/v1/media/blobs/" + team + "/" + id + "?expires=" + expires + "&signature=" + b.signature(team, id, expires)
}
func (b Blobs) Verify(team, id, expires, signature string) bool {
	if _, e := uuid.Parse(team); e != nil {
		return false
	}
	if _, e := uuid.Parse(id); e != nil {
		return false
	}
	t, e := strconv.ParseInt(expires, 10, 64)
	return e == nil && t >= time.Now().Unix() && t <= time.Now().Add(25*time.Hour).Unix() && hmac.Equal([]byte(signature), []byte(b.signature(team, id, expires)))
}
func (b Blobs) Download(ctx context.Context, team, rawURL, kind string) (Asset, error) {
	return b.DownloadWithID(ctx, team, uuid.NewString(), rawURL, kind)
}

func (b Blobs) DownloadWithID(ctx context.Context, team, id, rawURL, kind string) (Asset, error) {
	return b.downloadWithID(ctx, team, id, rawURL, kind, b.Client.Do)
}

func (b Blobs) downloadWithID(ctx context.Context, team, id, rawURL, kind string, fetch func(*http.Request) (*http.Response, error)) (Asset, error) {
	if file, err := os.Open(b.Path(team, id)); err == nil {
		defer file.Close()
		head := make([]byte, 512)
		n, _ := file.Read(head)
		mime := http.DetectContentType(head[:n])
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			return Asset{}, fmt.Errorf("invalid_image_result")
		}
		digest, err := checksumFile(b.Path(team, id))
		if err != nil {
			return Asset{}, err
		}
		return Asset{ID: id, Kind: kind, Mime: mime, Name: "generated", Size: info.Size(), Checksum: digest, CreatedAt: time.Now().UTC()}, nil
	}
	if !ValidURL(rawURL) {
		return Asset{}, ErrInvalid
	}
	req, e := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if e != nil {
		return Asset{}, e
	}
	resp, e := fetch(req)
	if e != nil {
		return Asset{}, e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return Asset{}, fmt.Errorf("media_download_failed")
	}
	reader := bufio.NewReader(resp.Body)
	head, _ := reader.Peek(512)
	mime := http.DetectContentType(head)
	limit := int64(MaxVideo)
	name := "generated.mp4"
	if kind == "svg" {
		limit = MaxUpload
		name = "generated.svg"
	} else if kind == "image" || kind == "raster" {
		limit = MaxUpload
		// 8K 无损图可能超过参考图上传上限；只提高此类上游结果的落盘上限。
		if kind == "raster" {
			limit = 256 << 20
		}
		switch mime {
		case "image/png":
			name = "generated.png"
		case "image/jpeg":
			name = "generated.jpg"
		case "image/webp":
			name = "generated.webp"
		default:
			return Asset{}, fmt.Errorf("invalid_image_result")
		}
	} else if mime != "video/mp4" {
		return Asset{}, fmt.Errorf("invalid_video_result")
	}
	id, n, digest, e := b.PutWithIDAndChecksum(team, id, reader, limit)
	if e != nil {
		return Asset{}, e
	}
	return Asset{ID: id, Kind: kind, Mime: mime, Name: name, Size: n, Checksum: digest, CreatedAt: time.Now().UTC()}, nil
}
