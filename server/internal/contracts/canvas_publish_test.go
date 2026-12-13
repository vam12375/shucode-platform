package contracts

import (
	"encoding/json"
	"os"
	"testing"
)

func TestCanvasPublishCommandFixtures(t *testing.T) {
	data, err := os.ReadFile("testdata/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []struct {
			Body  map[string]any
			Valid bool
		} `json:"canvasPublishCommands"`
	}
	if err = json.Unmarshal(data, &f); err != nil || len(f.Cases) < 5 {
		t.Fatalf("missing publication vectors: %v", err)
	}
	for _, tc := range f.Cases {
		source, ok := CanvasPublishSource(tc.Body)
		if ok != tc.Valid || (ok && source != tc.Body["sourceAssetId"]) {
			t.Fatalf("publication contract mismatch: %v", tc)
		}
	}
}
