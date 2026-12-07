package contracts

import (
	"encoding/json"
	"os"
	"testing"
)

func TestConversationShareDigest(t *testing.T) {
	raw, err := os.ReadFile("testdata/conversation-share-digest.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Value  json.RawMessage
		SHA256 string
	}
	if err = json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if got, err := ConversationShareDigest(v.Value); err != nil || got != v.SHA256 {
		t.Fatalf("got %s, %v", got, err)
	}
	for _, invalid := range []string{`"\ud800"`, `{"key":1,"key":2}`, `null null`} {
		if _, err := ConversationShareDigest(json.RawMessage(invalid)); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
}
