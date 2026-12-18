package contracts

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestVideoEditingModelCatalogWire(t *testing.T) {
	raw, err := os.ReadFile("testdata/video-editing-models.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog []VideoEditingModelCatalog
	if err = json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	var expected, actual any
	if json.Unmarshal(raw, &expected) != nil || json.Unmarshal(encoded, &actual) != nil || !reflect.DeepEqual(expected, actual) {
		t.Fatalf("editing catalog wire drift: %s", encoded)
	}
}
