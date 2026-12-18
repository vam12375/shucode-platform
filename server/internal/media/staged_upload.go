package media

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

var ErrUploadSize = errors.New("media_size_limit")

// StagedUpload 仅由服务端对实际上传字节生成。不能把请求里的路径、文件头、长度或摘要当成落盘凭证。
type StagedUpload struct {
	path   string
	info   os.FileInfo
	head   []byte
	digest string
}

func (u *StagedUpload) Path() string   { return u.path }
func (u *StagedUpload) Size() int64    { return u.info.Size() }
func (u *StagedUpload) SHA256() string { return u.digest }
func (u *StagedUpload) MIME() string   { return http.DetectContentType(u.head) }
func (u *StagedUpload) Remove()        { _ = os.Remove(u.path) }

// StageUpload 将一份上传写入发布目录所在的持久卷。调用方始终要清理临时文件，发布成功后最终硬链接独立保留。
func StageUpload(root string, src io.Reader, limit int64) (*StagedUpload, error) {
	return stageUpload(root, "upload-*", src, limit)
}

func stageUpload(root, pattern string, src io.Reader, limit int64) (*StagedUpload, error) {
	dir := filepath.Join(root, ".uploads")
	if root == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if limit > 0 {
		src = io.LimitReader(src, limit+1)
	}
	buffer := bufio.NewReader(src)
	head, err := buffer.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	u := &StagedUpload{path: f.Name(), head: bytes.Clone(head)}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), buffer)
	info, statErr := f.Stat()
	closeErr := f.Close()
	if err := errors.Join(copyErr, statErr, closeErr); err != nil {
		u.Remove()
		return nil, err
	}
	if n != info.Size() || limit > 0 && n > limit {
		u.Remove()
		return nil, ErrUploadSize
	}
	u.info = info
	u.digest = hex.EncodeToString(h.Sum(nil))
	return u, nil
}

// 旧上传流程先写 multipart 临时文件，随后完整重写并二次哈希。发布时校验同一常规文件和实际大小，
// 只链接当前请求持有的临时文件；归档等需要独立副本的来源仍走读取并复制的路径。
func (b Blobs) PublishUpload(team string, u *StagedUpload, limit int64) (string, error) {
	id := uuid.NewString()
	if err := b.linkUpload(team, id, u, limit); err != nil {
		return "", err
	}
	return id, nil
}

func (b Blobs) linkUpload(team, id string, u *StagedUpload, limit int64) error {
	if u == nil || u.info == nil || team == "" || team == "." || team == ".." || filepath.Base(team) != team || uuid.Validate(id) != nil {
		return ErrInvalid
	}
	if u.Size() <= 0 || u.Size() > limit {
		return ErrUploadSize
	}
	fi, err := os.Lstat(u.path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(fi, u.info) || fi.Size() != u.Size() || !fi.ModTime().Equal(u.info.ModTime()) {
		return ErrConflict
	}
	dest := b.Path(team, id)
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	return os.Link(u.path, dest)
}
