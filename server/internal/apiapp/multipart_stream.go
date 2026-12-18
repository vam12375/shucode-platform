package apiapp

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/vam12375/shucode-platform/server/internal/media"
)

const defaultMultipartMaxFieldBytes int64 = 128 << 10

var errMultipartFileTooLarge = errors.New("multipart_file_too_large")

// streamedMultipartFile 表示已由 MultipartReader 边写持久盘边算 SHA-256 落盘的上传文件。
type streamedMultipartFile struct {
	FieldName string
	Filename  string
	TempPath  string
	Size      int64
	SHA256    string
	upload    *media.StagedUpload
}

func (f *streamedMultipartFile) Open() (*os.File, error) {
	return os.Open(f.TempPath)
}

type streamedMultipartForm struct {
	Values map[string][]string
	Files  map[string][]*streamedMultipartFile
	paths  []string
}

func (f *streamedMultipartForm) Value(name string) string {
	if f == nil {
		return ""
	}
	if vals := f.Values[name]; len(vals) > 0 {
		return vals[0]
	}
	return ""
}

func (f *streamedMultipartForm) FirstFile(name string) *streamedMultipartFile {
	if f == nil {
		return nil
	}
	if files := f.Files[name]; len(files) > 0 {
		return files[0]
	}
	return nil
}

func (f *streamedMultipartForm) RemoveAll() {
	if f == nil {
		return
	}
	for _, p := range f.paths {
		_ = os.Remove(p)
	}
	f.paths = nil
}

// parseStreamedMultipart 使用 http.Request.MultipartReader 流式消费 multipart/form-data，
// 将文件分片直接写入持久盘 spoolRoot/.uploads（彻底避开容器 /tmp tmpfs），并在单次写入中完成 SHA-256 计算。
func parseStreamedMultipart(r *http.Request, spoolRoot string, maxFileBytes, maxFieldBytes int64) (*streamedMultipartForm, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	if maxFieldBytes <= 0 {
		maxFieldBytes = defaultMultipartMaxFieldBytes
	}
	form := &streamedMultipartForm{
		Values: make(map[string][]string),
		Files:  make(map[string][]*streamedMultipartFile),
	}
	cleanupOnErr := func(err error) (*streamedMultipartForm, error) {
		form.RemoveAll()
		return nil, err
	}

	var totalFieldsBytes int64
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return cleanupOnErr(err)
		}
		name := part.FormName()
		if name == "" {
			_ = part.Close()
			continue
		}
		filename := part.FileName()
		if filename == "" {
			// 与 net/http ParseMultipartForm 口径一致：无 filename 的 part 视为普通文本字段。
			buf, readErr := io.ReadAll(io.LimitReader(part, maxFieldBytes+1))
			_ = part.Close()
			if readErr != nil {
				return cleanupOnErr(readErr)
			}
			if int64(len(buf)) > maxFieldBytes {
				return cleanupOnErr(errMultipartFileTooLarge)
			}
			totalFieldsBytes += int64(len(buf))
			if totalFieldsBytes > maxFieldBytes*4 {
				return cleanupOnErr(errMultipartFileTooLarge)
			}
			form.Values[name] = append(form.Values[name], string(buf))
			continue
		}

		upload, err := media.StageUpload(spoolRoot, part, maxFileBytes)
		if err != nil {
			return cleanupOnErr(err)
		}
		_ = part.Close()
		form.paths = append(form.paths, upload.Path())
		form.Files[name] = append(form.Files[name], &streamedMultipartFile{
			FieldName: name,
			Filename:  filename,
			TempPath:  upload.Path(),
			Size:      upload.Size(),
			SHA256:    upload.SHA256(),
			upload:    upload,
		})
	}
	return form, nil
}

func isUploadTooLargeErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errMultipartFileTooLarge) || errors.Is(err, media.ErrUploadSize) {
		return true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return true
	}
	// mime/multipart.Reader.NextPart 在读取首部边界扫描大体积噪声体时，
	// 底层 MaxBytesReader 触发后可能被包装为字符串或达到 NextPart 内部扫描上限。
	msg := err.Error()
	return strings.Contains(msg, "request body too large") || strings.Contains(msg, "message too large")
}

func depsUploadSpoolRoot(deps *Deps) string {
	if deps != nil && deps.Media != nil {
		return deps.Media.Blobs.Root
	}
	return ""
}
