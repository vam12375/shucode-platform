package contracts

import (
	"encoding/json"
	"os"
	"testing"
)

func TestCanvasLocalAckFixtures(t *testing.T) {
	raw, err := os.ReadFile("testdata/fixtures.json")
	var f struct {
		Cases []struct {
			Body  map[string]any
			Valid bool
		} `json:"canvasLocalAcks"`
	}
	if err != nil || json.Unmarshal(raw, &f) != nil || len(f.Cases) < 6 {
		t.Fatal("missing ack fixtures")
	}
	for _, tc := range f.Cases {
		if _, ok := CanvasLocalAcks(tc.Body); ok != tc.Valid {
			t.Fatalf("ack contract mismatch %v", tc)
		}
	}
}
