package media

import (
	"bytes"
	"context"
	"errors"
	"github.com/vam12375/shucode-platform/server/internal/netguard"
	"io"
	"net/http"
	"os"
	"testing"
)

func TestTokonVideoResultRecovery(t *testing.T) {
	const origin = "https://tokon.tech"
	const path = "/v1/videos/task-fixture/content"
	for _, tc := range []struct {
		name, base, result string
		auth               bool
	}{
		{"protected", origin + "/api/v3", origin + path, true},
		{"other provider", "https://provider.example", origin + path, false},
		{"foreign content", origin, "https://media.example" + path, false},
		{"different task", origin, origin + "/v1/videos/other/content", false},
		{"extra query", origin, origin + path + "?other=yes", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			ctx := t.Context()
			video, err := os.ReadFile("testdata/blue.mp4")
			if err != nil {
				t.Fatal(err)
			}
			p := f.project(t)
			f.s.Tick(ctx)
			p = current(t, f, p)
			if p.Shots[0].VideoTaskID != "task-fixture" {
				t.Fatal("missing accepted task")
			}
			p, err = f.s.Mutate(ctx, f.team, p.ID, p.Version, func(v *Project) error {
				v.Shots[0].Status, v.Shots[0].ResultURL = "video_ready", tc.result
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			first := 0
			key := "old-fixture"
			client := &http.Client{Transport: referenceTransport(func(r *http.Request) (*http.Response, error) {
				s := http.StatusOK
				headers := make(http.Header)
				switch r.URL.String() {
				case tc.result:
					first++
					wantAuth := ""
					if tc.auth {
						wantAuth = "Bearer " + key
					}
					if r.Header.Get("Authorization") != wantAuth {
						t.Error("incorrect result credentials")
						s = http.StatusUnauthorized
					} else if first == 1 {
						s = http.StatusServiceUnavailable
					}
				default:
					t.Fatalf("unexpected result request")
				}
				return &http.Response{StatusCode: s, Header: headers, Body: io.NopCloser(bytes.NewReader(video)), Request: r}, nil
			})}
			f.s.Blobs.Client = client
			f.s.Provider = func(context.Context, Model) (Provider, error) {
				return Provider{BaseURL: tc.base, Adapter: "ark", Key: key, Client: client}, nil
			}
			f.s.Tick(ctx)
			key = "rotated-fixture"
			f.s.Tick(ctx)
			f.s.Tick(ctx)
			p = current(t, f, p)
			if p.Shots[0].Status != "succeeded" || p.Shots[0].OutputAssetID == "" || f.submits.Load() != 1 || f.queries.Load() != 0 || first != 2 {
				t.Fatalf("status=%s submits=%d queries=%d downloads=%d", p.Shots[0].Status, f.submits.Load(), f.queries.Load(), first)
			}
		})
	}
}

func TestTokonVideoRedirectUsesPublicDownloadClient(t *testing.T) {
	for _, location := range []string{"https://cdn.example/output.mp4", "http://cdn.example/file", "https://user@cdn.example/file", "https://127.0.0.1/file"} {
		t.Run(location, func(t *testing.T) {
			const original = "https://tokon.tech/v1/videos/task/content"
			upstreamRequests, publicRequests := 0, 0
			p := Provider{Key: "fixture", Client: &http.Client{Transport: referenceTransport(func(req *http.Request) (*http.Response, error) {
				upstreamRequests++
				if req.URL.String() != original || req.Header.Get("Authorization") != "Bearer fixture" {
					t.Fatal("unexpected authenticated request")
				}
				h := make(http.Header)
				h.Set("Location", location)
				return &http.Response{StatusCode: 302, Header: h, Body: http.NoBody, Request: req}, nil
			})}}
			publicClient := &http.Client{Transport: referenceTransport(func(req *http.Request) (*http.Response, error) {
				publicRequests++
				if req.URL.String() != location || req.Header.Get("Authorization") != "" || req.Header.Get("Referer") != "" {
					t.Fatal("unexpected CDN request")
				}
				h := make(http.Header)
				h.Set("Location", "https://other.example/file")
				return &http.Response{StatusCode: 302, Header: h, Body: http.NoBody, Request: req}, nil
			})}
			if location == "https://127.0.0.1/file" {
				publicClient = tokonVideoCDNClient
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, original, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := p.fetchTokonVideoContent(req, publicClient)
			if location == "https://cdn.example/output.mp4" {
				if err != nil || resp.StatusCode != 302 || publicRequests != 1 {
					t.Fatalf("public redirect: requests=%d err=%v", publicRequests, err)
				}
				resp.Body.Close()
			} else if location == "https://127.0.0.1/file" {
				if !errors.Is(err, netguard.ErrBlockedTarget) {
					t.Fatalf("loopback redirect: %v", err)
				}
			} else if err == nil || publicRequests != 0 {
				t.Fatalf("invalid redirect: requests=%d err=%v", publicRequests, err)
			}
			if upstreamRequests != 1 {
				t.Fatalf("upstream requests=%d", upstreamRequests)
			}
		})
	}
}
