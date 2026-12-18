package teamassets

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/vam12375/shucode-platform/server/internal/media"
)

func TestTeamAssetPublishStagedBytesAndVerifyContentHash(t *testing.T) {
	s := newTestService(t)
	team := createTestTeam(t, s.Repository)
	id, user := uuid.NewString(), uuid.NewString()
	file, err := media.StageUpload(s.Blobs.Root, strings.NewReader("team content"), MaxAssetBytes)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Remove()
	if _, err = s.UploadStaged(t.Context(), team, user, "author", id, "team.txt", file, strings.Repeat("a", 64)); !errors.Is(err, ErrContentHash) {
		t.Fatalf("digest mismatch: %v", err)
	}
	if got := blobCount(t, s.Blobs.Root); got != 1 {
		t.Fatalf("expected only spool, got %d files", got)
	}
	if _, err = s.UploadStaged(t.Context(), team, user, "author", id, "team.txt", file, file.SHA256()); err != nil {
		t.Fatal(err)
	}
	record, err := s.Repository.Get(t.Context(), team, id)
	if err != nil || record == nil || record.SHA256 != file.SHA256() {
		t.Fatalf("metadata: %+v err=%v", record, err)
	}
	spool, err := os.Stat(file.Path())
	if err != nil {
		t.Fatal(err)
	}
	final, err := os.Stat(s.Blobs.Path(team, record.BlobID))
	if err != nil || !os.SameFile(spool, final) {
		t.Fatalf("uploaded file was copied: %v", err)
	}
	file.Remove()
	if got := blobCount(t, s.Blobs.Root); got != 1 {
		t.Fatalf("expected only published file, got %d files", got)
	}
}
