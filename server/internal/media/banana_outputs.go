package media

import (
	"context"
	"encoding/xml"
	"image"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
)

// 报价用于提交前展示，不能用估计图层数替代实际交付数。
func imageTaskQuote(m Model, inputs int) int64 {
	switch m.ImageTask {
	case "layer":
		return 4 * m.PriceMicro
	case "svg_layering":
		return 2 * m.PriceMicro
	case "upscale":
		return int64(inputs) * m.PriceMicro
	default:
		return m.PriceMicro
	}
}

func (s *Service) validateBananaReference(ctx context.Context, team string, m Model, asset Asset) error {
	if !seedreamIDs(team, asset.ID) || asset.Kind != "image" || asset.Internal || !slices.Contains([]string{"image/png", "image/jpeg", "image/webp"}, asset.Mime) || asset.Size <= 0 || asset.Size > MaxUpload {
		return ErrInvalid
	}
	path := s.Blobs.Path(team, asset.ID)
	f, err := os.Open(path)
	if err != nil {
		return ErrInvalid
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != asset.Size {
		return ErrInvalid
	}
	var head [512]byte
	n, _ := f.Read(head[:])
	if http.DetectContentType(head[:n]) != asset.Mime {
		return ErrInvalid
	}
	if m.ImageTask != "upscale" || m.Resolutions[0] != "8K" {
		return nil
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return ErrInvalid
	}
	cfg, _, err := image.DecodeConfig(f)
	if err != nil && asset.Mime == "image/webp" {
		w, h, ok := probeSeedreamImageSize(ctx, path)
		if !ok {
			return ErrInvalid
		}
		cfg.Width, cfg.Height = w, h
	} else if err != nil {
		return ErrInvalid
	}
	if int64(cfg.Width)*int64(cfg.Height) < 2097153 {
		return ErrInvalid
	}
	return nil
}

// SVG 只作为可下载的矢量原件，同任务中的 PNG 承担预览。拒绝脚本、事件、外部引用及非 SVG 文档。
func validSVGDocument(reader io.Reader) bool {
	d := xml.NewDecoder(reader)
	depth := 0
	found := false
	for {
		token, err := d.Token()
		if err == io.EOF {
			return found && depth == 0
		}
		if err != nil {
			return false
		}
		switch v := token.(type) {
		case xml.Directive:
			return false
		case xml.ProcInst:
			if v.Target != "xml" || found {
				return false
			}
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(strings.TrimPrefix(string(v), "\ufeff")) != "" {
				return false
			}
		case xml.StartElement:
			if depth == 0 {
				if found || v.Name.Local != "svg" || v.Name.Space != "" && v.Name.Space != "http://www.w3.org/2000/svg" {
					return false
				}
				found = true
			}
			depth++
			switch strings.ToLower(v.Name.Local) {
			case "script", "foreignobject", "iframe", "embed", "object", "set", "animate", "animatetransform", "animatemotion":
				return false
			}
			for _, attr := range v.Attr {
				name := strings.ToLower(attr.Name.Local)
				value := strings.ToLower(strings.TrimSpace(attr.Value))
				if strings.HasPrefix(name, "on") || name == "src" || name == "href" && !strings.HasPrefix(value, "#") && !strings.HasPrefix(value, "data:image/png;base64,") && !strings.HasPrefix(value, "data:image/jpeg;base64,") {
					return false
				}
			}
		case xml.EndElement:
			depth--
		}
	}
}
