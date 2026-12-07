package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/contracts"
)

func TestConversationShareArtifactAdmission(t *testing.T) {
	for _, impl := range []string{"memory", "postgres"} {
		t.Run(impl, func(t *testing.T) {
			var st PlatformStore
			if impl == "postgres" {
				st = NewIntegrationPostgres(t)
			} else {
				mem, close := newMemoryForTest(t)
				defer close()
				st = mem
			}
			ctx := context.Background()
			actor, err := st.CreateUser(ctx, UserInput{Email: "artifact-owner@example.test", PasswordHash: "x", DisplayName: "owner", Role: RoleUser})
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			share := ConversationShare{ID: "share-artifact", OwnerID: actor.ID, RequestID: "upload-request", Title: "file", AccessMode: "private", PayloadSHA256: "draft", Code: "artifact-share-code", CreatedAt: at, ExpiresAt: at.Add(time.Hour), ArtifactCount: 1}
			if _, err = st.PrepareConversationShare(ctx, share); err != nil {
				t.Fatal(err)
			}
			artifact := ConversationShareArtifact{ID: "share-artifact-1", Descriptor: json.RawMessage(`{"artifact_id":"share-artifact-1"}`), Data: []byte("file")}
			descriptors, _ := json.Marshal([]json.RawMessage{artifact.Descriptor})
			digest, err := contracts.ConversationShareDigest(descriptors)
			if err != nil {
				t.Fatal(err)
			}
			integrity, _ := json.Marshal(map[string]string{"artifact_set_sha256": digest})
			rows := json.RawMessage(`[{"id":"row"}]`)
			if _, err = st.ConfirmConversationShare(ctx, share.ID, actor.ID, rows, integrity, at); !errors.Is(err, ErrConversationShareConflict) {
				t.Fatalf("confirmed missing artifact: %v", err)
			}
			for _, tc := range []struct {
				owner string
				at    time.Time
			}{{"another", at}, {actor.ID, share.ExpiresAt}} {
				if err := st.PutConversationShareArtifact(ctx, share.ID, tc.owner, artifact, tc.at); !errors.Is(err, ErrConversationShareNotFound) {
					t.Fatalf("unauthorized upload: %v", err)
				}
			}
			for range 2 {
				if err := st.PutConversationShareArtifact(ctx, share.ID, actor.ID, artifact, at); err != nil {
					t.Fatalf("retry: %v", err)
				}
			}
			changed := artifact
			changed.Descriptor = json.RawMessage(`{"artifact_id":"share-artifact-1","sha256":"changed"}`)
			if err := st.PutConversationShareArtifact(ctx, share.ID, actor.ID, changed, at); !errors.Is(err, ErrConversationShareConflict) {
				t.Fatalf("overwritten: %v", err)
			}
			extra := artifact
			extra.ID = "share-artifact-2"
			if err := st.PutConversationShareArtifact(ctx, share.ID, actor.ID, extra, at); !errors.Is(err, ErrConversationShareConflict) {
				t.Fatalf("exceeded count: %v", err)
			}
			if _, err = st.ConfirmConversationShare(ctx, share.ID, actor.ID, rows, json.RawMessage(`{"artifact_set_sha256":"bad"}`), at); !errors.Is(err, ErrConversationShareConflict) {
				t.Fatalf("published different digest: %v", err)
			}
			if _, err = st.ConfirmConversationShare(ctx, share.ID, actor.ID, rows, integrity, at); err != nil {
				t.Fatal(err)
			}
			if err = st.PutConversationShareArtifact(ctx, share.ID, actor.ID, artifact, at); !errors.Is(err, ErrConversationShareConflict) {
				t.Fatalf("accepted upload after confirmation: %v", err)
			}
			stored, err := st.GetConversationShareArtifact(ctx, share.ID, artifact.ID)
			if err != nil || stored == nil || string(stored.Data) != "file" {
				t.Fatalf("read back: %+v %v", stored, err)
			}
			if _, err := st.DeleteExpiredConversationShares(ctx, at); err != nil {
				t.Fatal(err)
			}
			if _, err := st.DeleteExpiredConversationShares(ctx, share.ExpiresAt.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if found, err := st.GetPublishedConversationShare(ctx, share.Code); err != nil || found != nil {
				t.Fatalf("expired projection was retained: %v %v", found, err)
			}
			if found, err := st.GetConversationShareArtifact(ctx, share.ID, artifact.ID); err != nil || found != nil {
				t.Fatalf("expired attachment was retained: %v %v", found, err)
			}
		})
	}
}
