package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestConversationShareLifecycle(t *testing.T) {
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
			owner, err := st.CreateUser(ctx, UserInput{Email: "share@example.test", PasswordHash: "x", DisplayName: "Share owner", Role: RoleUser})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now().UTC().Truncate(time.Microsecond)
			input := ConversationShare{ID: "prep-id", OwnerID: owner.ID, RequestID: "request", Title: "Session", AccessMode: "private", PayloadSHA256: "payload", Code: "public-code", CreatedAt: start, ExpiresAt: start.Add(time.Hour)}
			s, err := st.PrepareConversationShare(ctx, input)
			if err != nil || s == nil || s.ID != input.ID {
				t.Fatalf("prepare: %+v, %v", s, err)
			}
			for _, code := range []string{input.ID, input.Code} {
				if s, err := st.GetPublishedConversationShare(ctx, code); s != nil || err != nil {
					t.Fatalf("unconfirmed share exposed: %v %v", s, err)
				}
			}
			var wg sync.WaitGroup
			for i := range 5 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					retry := input
					retry.Code, retry.ID = fmt.Sprintf("code-%d", i), fmt.Sprintf("retry-%d", i)
					s, err := st.PrepareConversationShare(ctx, retry)
					if err != nil || s == nil || s.ID != input.ID || s.Code != input.Code {
						t.Errorf("prepare retry: %v %v", s, err)
					}
				}()
			}
			wg.Wait()
			rows := json.RawMessage(`[{"id":"turn","text":"hello"}]`)
			integrity := json.RawMessage(`{"artifact_set_sha256":"4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945","projection_sha256":"rows"}`)
			for _, tc := range []struct {
				owner string
				at    time.Time
			}{{"another-owner", start}, {owner.ID, input.ExpiresAt}} {
				if _, err := st.ConfirmConversationShare(ctx, input.ID, tc.owner, rows, integrity, tc.at); !errors.Is(err, ErrConversationShareNotFound) {
					t.Fatalf("unauthorized/expired confirm: %v", err)
				}
			}
			for range 2 {
				s, err := st.ConfirmConversationShare(ctx, input.ID, owner.ID, rows, integrity, start)
				if err != nil || s == nil || s.Code != input.Code {
					t.Fatalf("confirm retry: %v %v", s, err)
				}
			}
			if _, err := st.ConfirmConversationShare(ctx, input.ID, owner.ID, json.RawMessage("[]"), integrity, start); !errors.Is(err, ErrConversationShareConflict) {
				t.Fatalf("changed confirm: %v", err)
			}
			read, err := st.GetPublishedConversationShare(ctx, input.Code)
			if err != nil || read == nil || !sameShareJSON(read.Rows, rows) {
				t.Fatalf("read: %v %v", read, err)
			}
			read.Rows[0] = 'x'
			again, err := st.GetConversationShare(ctx, input.ID)
			if err != nil || again == nil || !sameShareJSON(again.Rows, rows) {
				t.Fatalf("read mutated storage: %v %v", again, err)
			}
		})
	}
}
