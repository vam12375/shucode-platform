package gwapp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

func TestMultilineUsageAndHTTPSettlement(t *testing.T) {
	for _, tc := range []struct {
		spec   protocolSpec
		stream string
	}{
		{buildOpenAISpec(), "data: {\"choices\":[],\r\ndata: \"usage\":{\"prompt_tokens\":10,\r\ndata: \"completion_tokens\":2}}\r\n\r\ndata: [DONE]\r\n\r\n"},
		{buildOpenAIResponsesSpec(), "event: response.completed\ndata: {\"type\":\"response.completed\",\ndata: \"response\":{\"id\":\"resp_test\",\ndata: \"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\n"},
		{buildAnthropicSpec(), "event: message_start\ndata: {\"message\":\ndata: {\"usage\":{\"input_tokens\":10}}}\n\nevent: message_delta\ndata: {\"usage\":\ndata: {\"output_tokens\":2}}\n\nevent: message_stop\ndata: {}\n\n"},
	} {
		t.Run(tc.spec.routePath, func(t *testing.T) {
			check := func(scanner streamScanner) {
				t.Helper()
				if scanner.Dropped() != 0 || !scanner.UsageComplete() || scanner.Usage() != (UsageCounts{InputTokens: 10, OutputTokens: 2}) {
					t.Fatalf("多行 SSE 计量不完整: %+v dropped=%d", scanner.Usage(), scanner.Dropped())
				}
				if s, ok := scanner.(*ResponsesScanner); ok && s.ResponseID() != "resp_test" {
					t.Fatalf("Responses ID = %q", s.ResponseID())
				}
			}
			for split := 0; split <= len(tc.stream); split++ {
				scanner, standalone := tc.spec.newScanner(), tc.spec.newScanner()
				var filter providerEventFilter
				var out strings.Builder
				for _, chunk := range []string{tc.stream[:split], tc.stream[split:]} {
					standalone.Push(chunk)
					visible, err := filter.pushWithScanner([]byte(chunk), scanner)
					if err != nil {
						t.Fatalf("split %d: %v", split, err)
					}
					out.Write(visible)
				}
				check(scanner)
				check(standalone)
				if out.String() != tc.stream {
					t.Fatalf("split %d 改写成功帧: %q", split, out.String())
				}
			}

			f := newGatewayFixture(t, nil)
			f.setHandler(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for line := range strings.SplitAfterSeq(tc.stream, "\n") {
					io.WriteString(w, line)
					w.(http.Flusher).Flush()
				}
			})
			server := httptest.NewServer(f.engine)
			defer server.Close()
			req, err := http.NewRequest(http.MethodPost, server.URL+tc.spec.routePath, strings.NewReader(`{"model":"claude-sonnet-4-5","stream":true}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+f.token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || string(body) != tc.stream {
				t.Fatalf("HTTP 响应异常: %d %q %v", resp.StatusCode, body, err)
			}
			records := f.usageRecords()
			if len(records) != 1 || records[0].ErrorType != "" || records[0].Status != store.UsageStatusOk ||
				records[0].InputTokens != 10 || records[0].OutputTokens != 2 || f.team().UsedCredits != "0.00006000" {
				t.Fatalf("应按完整用量精确结算一次: %+v", records)
			}
		})
	}
}

func TestMultilineInvalidEventDoesNotBillPartialJSON(t *testing.T) {
	scanner := NewOpenAIScanner()
	var filter providerEventFilter
	payload := "data: {\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":3}}\ndata: invalid\n\ndata: [DONE]\n\n"
	_, err := filter.pushWithScanner([]byte(payload), scanner)
	if err != nil || scanner.UsageObserved() || scanner.Dropped() != 1 {
		t.Fatalf("非法事件不能按局部 JSON 计费: %+v %v", scanner, err)
	}
}

func TestUpstreamErrorBodyDrainDeadline(t *testing.T) {
	for _, status := range []int{400, 429, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := newGatewayFixture(t, func(env *Env, _ *gatewayFixture) {
				env.ReservationTTL = 3 * time.Second
			})
			ctx := context.Background()
			for i := range 2 {
				p, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
					Name: fmt.Sprintf("drain-%d", i), BaseURL: f.upstream.URL, Protocol: store.ProtocolOpenAIChatCompletions,
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.store.CreateUpstreamRoute(ctx, store.CreateUpstreamRouteInput{
					ModelID: "claude-sonnet-4-5", ProviderID: p.ID, Priority: int64(i), Weight: 1, Enabled: true,
				}); err != nil {
					t.Fatal(err)
				}
			}
			var calls atomic.Int32
			f.setHandler(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(status)
					w.(http.Flusher).Flush()
					<-r.Context().Done()
					return
				}
				io.WriteString(w, openAISuccessBody)
			})
			before := time.Now()
			rec := f.do(http.MethodPost, "/v1/chat/completions", f.token, `{"model":"claude-sonnet-4-5"}`)
			records := f.usageRecords()
			if time.Since(before) >= 2*time.Second || len(records) != 1 {
				t.Fatalf("错误响应排空未及时完成或重复结算: %d %+v", rec.Code, records)
			}
			if status == 400 {
				if rec.Code != status || calls.Load() != 1 || records[0].CreditsMicro != 0 {
					t.Fatalf("不可重试的响应不应切换渠道: %d %+v", rec.Code, records)
				}
			} else if rec.Code != 200 || calls.Load() != 2 || records[0].Status != store.UsageStatusOk || records[0].CreditsMicro == 0 {
				t.Fatalf("应切换至第二渠道并按真实用量结算: %d %+v", rec.Code, records)
			}
		})
	}
}

func TestMultilineResponsesErrorKeepsUsageAndRedactsDetails(t *testing.T) {
	input := []byte("event: response.failed\r\n" +
		"data: {\"type\":\"response.failed\",\r\n" +
		"data: \"response\":{\"id\":\"resp_failed\",\"status\":\"failed\",\r\n" +
		"data: \"error\":{\"message\":\"internal-upstream-diagnostic\"},\r\n" +
		"data: \"usage\":{\"input_tokens\":13,\"output_tokens\":4}}}\r\n\r\n")
	scanner := NewResponsesScanner()
	var filter providerEventFilter
	var out strings.Builder
	for i := range input {
		visible, err := filter.pushWithScanner(input[i:i+1], scanner)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(visible)
	}
	if !scanner.UsageComplete() || scanner.Dropped() != 0 || scanner.ResponseID() != "resp_failed" ||
		scanner.Usage() != (UsageCounts{InputTokens: 13, OutputTokens: 4}) {
		t.Fatalf("错误事件的合法用量丢失: %+v", scanner)
	}
	if strings.Contains(out.String(), "internal-upstream-diagnostic") || !strings.Contains(out.String(), publicProviderFailure) ||
		!strings.Contains(out.String(), `"input_tokens":13`) {
		t.Fatalf("多行错误事件脱敏或用量异常: %s", out.String())
	}
}

func BenchmarkSSEForwardUsage(b *testing.B) {
	deltas := strings.Repeat("data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n", 256)
	for _, tc := range []struct{ name, usage string }{
		{"single", "data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n"},
		{"multiline", "data: {\"usage\":{\"prompt_tokens\":10,\ndata: \"completion_tokens\":5}}\n\n"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			chunk := []byte(deltas + tc.usage + "data: [DONE]\n\n")
			b.SetBytes(int64(len(chunk)))
			b.ReportAllocs()
			for b.Loop() {
				var filter providerEventFilter
				scanner := NewOpenAIScanner()
				out, err := filter.pushWithScanner(chunk, scanner)
				if err != nil || len(out) != len(chunk) || !scanner.UsageComplete() {
					b.Fatal("SSE 计量或转发失败", err)
				}
			}
		})
	}
}
