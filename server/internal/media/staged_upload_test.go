package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadPublishesStagedFileOnce(t *testing.T) {
	f := setup(t)
	s := f.s
	s.ReferenceProbe = func(context.Context, string) (ReferenceMetadata, error) {
		return ReferenceMetadata{DurationSeconds: 3, Width: 320, Height: 240}, nil
	}
	video := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}, make([]byte, 1<<20)...)
	source, err := s.UploadReference(t.Context(), f.team, "source.mp4", bytes.NewReader(video), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"source", "canvas", "video", "audio"} {
		t.Run(kind, func(t *testing.T) {
			payload := video
			if kind == "audio" {
				payload = narrationFixtureWAV(3)
			}
			file, err := StageUpload(s.Blobs.Root, bytes.NewReader(payload), int64(len(payload)))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Remove()
			var a Asset
			switch kind {
			case "source":
				a, err = s.UploadReferenceFile(t.Context(), f.team, "original.mp4", file, "")
			case "canvas":
				a, err = s.UploadCanvasFileForUser(t.Context(), f.team, "clip.mp4", "", file, AssetActor{}, true)
			default:
				a, err = s.UploadReferenceSegment(t.Context(), f.team, source.ID, source.Checksum, 0, 3, kind, file)
			}
			if err != nil {
				t.Fatal(err)
			}
			path := s.Blobs.Path(f.team, a.ID)
			info, err := os.Stat(path)
			if err != nil || !os.SameFile(file.info, info) || a.Checksum != fmt.Sprintf("%x", sha256.Sum256(payload)) || a.Size != int64(len(payload)) {
				t.Fatalf("replaced uploaded file or digest: %+v, err=%v", a, err)
			}
			file.Remove()
			if _, err := os.Stat(file.Path()); !os.IsNotExist(err) {
				t.Fatalf("spool retained: %v", err)
			}
			stored, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(stored, payload) {
				t.Fatalf("published bytes changed: %v", err)
			}
		})
	}
}

func TestStageUploadRejectsOversizeAndReplacedFile(t *testing.T) {
	b := Blobs{Root: t.TempDir()}
	if _, err := StageUpload(b.Root, strings.NewReader("1234"), 3); !errors.Is(err, ErrUploadSize) {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(filepath.Join(b.Root, ".uploads")); err != nil || len(files) > 0 {
		t.Fatalf("oversized upload retained: %v %v", files, err)
	}
	file, err := StageUpload(b.Root, strings.NewReader("1234"), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Remove()
	if _, err := b.PublishUpload("team", file, 3); !errors.Is(err, ErrUploadSize) {
		t.Fatalf("type limit ignored: %v", err)
	}
	swap := filepath.Join(b.Root, "swap")
	if err := os.WriteFile(swap, []byte("abcd"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(swap, file.Path()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PublishUpload("team", file, 4); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatched inode accepted: %v", err)
	}
}
