package media

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type mockPortraitTransport struct{ t *testing.T }

func (m mockPortraitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(r.Body)
	if r.Method != "POST" || !strings.Contains(string(raw), "GroupType") || r.URL.Query().Get("Action") != "ListAssets" || r.Header.Get("Authorization") == "" {
		m.t.Error("missing request fields")
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"ResponseMetadata":{"RequestId":"fixture","Action":"ListAssets","Service":"ark","Version":"2024-01-01","Region":"cn-beijing"},"Result":{"Items":[{"Id":"asset-synthetic","URL":"https://example.invalid/p.jpg","Name":"苏夏","GroupId":"g","AssetType":"Image","ProjectName":"demo","Status":"Active"}],"NextToken":"next"}}`))}, nil
}
func TestPortraitSDK(t *testing.T) {
	read := arkPortraitReader("test", "synthetic", mockPortraitTransport{t})
	result, err := read(context.Background(), "ListAssets", map[string]any{"Filter": map[string]any{"GroupType": "AIGC"}})
	if err != nil || len(result.Items) != 1 || result.Items[0].Id != "asset-synthetic" || result.NextToken != "next" {
		t.Fatal("unexpected response", err, result)
	}
}
