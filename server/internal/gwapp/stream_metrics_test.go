package gwapp

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/gatewaystats"
)

const chatMetricDelta = "data: " + `{"id":"chatcmpl-local-1","object":"chat.completion.chunk","created":1,"model":"local-sse","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}` + "\n\n"
const chatMetricDone = "data: [DONE]\n\n"

func TestStreamMetricsGatewayEOF(t *testing.T) {
	f := newGatewayFixture(t, nil)
	var m StreamMetrics
	f.engine = New(Deps{
		Store: f.store, Env: f.env, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
		HTTPClient: f.upstream.Client(), StreamMetrics: &m,
	})
	for _, done := range []string{chatMetricDone, ""} {
		raw := chatMetricDelta + "data: " + `{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3}}` + "\n\n" + done
		f.setHandler(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, raw)
		})
		resp := f.do(http.MethodPost, "/v1/chat/completions", f.token, `{"model":"claude-sonnet-4-5","stream":true}`)
		if resp.Code != http.StatusOK || resp.Body.String() != raw {
			t.Fatalf("观测不应改写转发内容，状态码 %d", resp.Code)
		}
	}
	var out gatewaystats.Snapshot
	m.Snapshot(time.Now(), &out)
	if out.Streams != 2 || out.TTFTSamples != 2 || out.Interrupted != 1 {
		t.Fatalf("两个 HTTP 200 中只有带 DONE 的流正常完成: %+v", out)
	}
	if records := f.usageRecords(); len(records) != 2 || records[0].CreditsMicro != records[1].CreditsMicro || records[0].CreditsMicro == 0 {
		t.Fatalf("观测不应改变合法用量的实际扣费: %+v", records)
	}
}

func TestStreamMetricsProtocolsAndChunks(t *testing.T) {
	for _, tc := range []struct {
		spec              protocolSpec
		meta, delta, done string
	}{
		{buildOpenAISpec(),
			"data: " + `{"choices":[{"delta":{"role":"assistant","content":null}},{"delta":{"content":"","reasoning_content":"推理"}}]}` + "\n\n",
			chatMetricDelta,
			"data: {\"usage\":{\"prompt_tokens\":7,\r\ndata: \"completion_tokens\":3}}\r\n\r\n" + chatMetricDone},
		{buildAnthropicSpec(),
			"event: message_start\ndata: {\"message\":{\"usage\":{\"input_tokens\":7}}}\n\n" +
				"data: " + `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"abc"}}` + "\n\n",
			"event: content_block_delta\r\ndata: {\"delta\":\r\ndata: {\"type\":\"text_delta\",\"text\":\"字\"}}\r\n\r\n",
			"event: message_delta\ndata: {\"usage\":{\"output_tokens\":3}}\n\nevent: message_stop\ndata: {}\n\n"},
		{buildOpenAIResponsesSpec(),
			"data: " + `{"type":"response.reasoning_text.delta","delta":"推理"}` + "\n\n" +
				"data: " + `{"type":"response.output_text.delta","delta":""}` + "\n\n",
			"data: " + `{"type":"response.output_text.delta","delta":"字"}` + "\r\r",
			"data: " + `{"type":"response.\u0063ompleted","response":{"usage":{"input_tokens":7,"output_tokens":3}}}` + "\n\n"},
	} {
		t.Run(tc.spec.routePath, func(t *testing.T) {
			base := time.Unix(100, 0)
			var m StreamMetrics
			o := m.Start(base)
			s := tc.spec.newScanner()
			frames := o.Observe(s)
			var filter providerEventFilter
			write := func(raw string, delay time.Duration) {
				t.Helper()
				for _, b := range []byte(raw) {
					visible, err := filter.pushWithScanner([]byte{b}, frames)
					if err != nil {
						t.Fatal(err)
					}
					if len(visible) > 0 {
						o.Written(base.Add(delay))
					}
				}
			}
			write(tc.meta, time.Second)
			write(tc.delta, 2500*time.Millisecond)
			var snapshot gatewaystats.Snapshot
			m.Snapshot(base.Add(3*time.Second), &snapshot)
			if snapshot.TTFTSamples != 1 || snapshot.TTFTP95Ms != 2500 || snapshot.Streams != 0 {
				t.Fatalf("首字含排队，已见首字的在途请求不能算结束: %+v", snapshot)
			}
			write(": ping\n\n", 3*time.Second)
			write(tc.delta, 3500*time.Millisecond)
			write(tc.delta, 5*time.Second)
			write(tc.done, 10*time.Second)
			o.End(base.Add(11*time.Second), false)
			o.End(base.Add(12*time.Second), true)
			m.Snapshot(base.Add(12*time.Second), &snapshot)
			if snapshot.TTFTSamples != 1 || snapshot.Streams != 1 || snapshot.Stalled != 1 || snapshot.Interrupted != 0 {
				t.Fatalf("一条流多次停顿只计一次，完成幂等: %+v", snapshot)
			}
			if !s.UsageComplete() || s.Usage() != (UsageCounts{InputTokens: 7, OutputTokens: 3}) {
				t.Fatalf("观测改变了多行计量结果: %+v", s)
			}
		})
	}
}

func TestStreamMetricsTerminalAndVisibleContent(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		spec                     protocolSpec
		raw                      string
		write, aborted           bool
		wantFirst, wantInterrupt int
	}{
		{"EOF 缺少 DONE", buildOpenAISpec(), chatMetricDelta, true, false, 1, 1},
		{"usage 不表示交付", buildOpenAISpec(), "data: " + `{"usage":{"prompt_tokens":7,"completion_tokens":3}}` + "\n\n", true, false, 0, 1},
		{"写入失败", buildOpenAISpec(), chatMetricDelta + chatMetricDone, false, true, 0, 1},
		{"显式中断", buildOpenAISpec(), chatMetricDelta + chatMetricDone, true, true, 1, 1},
		{"工具元数据", buildOpenAISpec(), "data: " + `{"choices":[{"delta":{"tool_calls":[{"content":"tool"}],"role":"assistant"}}],"debug":{"choices":[{"delta":{"content":"debug"}}]}}` + "\n\n" + chatMetricDone, true, false, 0, 0},
		{"转义和第二选项", buildOpenAISpec(), "data: " + `{"extra":[{"k":"\",}\\"}],"ch\u006fices":[{"delta":{}},{"delta":{"c\u006fntent":" "}}]}` + "\n\n" + chatMetricDone, true, false, 1, 0},
		{"错误正文将被脱敏", buildOpenAISpec(), "data: " + `{"choices":[{"delta":{"content":"忽略"}}],"error":{"message":"x"}}` + "\n\n" + chatMetricDone, true, false, 0, 1},
		{"非法 JSON", buildOpenAISpec(), "data: " + `{"choices":[{"delta":{"content":"bad"}}]` + "\n\n", true, false, 0, 1},
		{"Anthropic 忽略 DONE", buildAnthropicSpec(), chatMetricDone, true, false, 0, 1},
		{"首块含文本", buildAnthropicSpec(), "data: " + `{"type":"content_block_start","content_block":{"type":"text","text":"字"}}` + "\n\n" + "data: " + `{"type":"message_stop"}` + "\n\n", true, false, 1, 0},
		{"Responses 不完整", buildOpenAIResponsesSpec(), "data: " + `{"type":"response.incomplete"}` + "\n\n", true, false, 0, 1},
		{"Responses 失败", buildOpenAIResponsesSpec(), "data: " + `{"type":"response.failed","response":{"error":{"message":"x"}}}` + "\n\n", true, false, 0, 1},
		{"Responses 完成摘要", buildOpenAIResponsesSpec(), "data: " + `{"type":"response.completed","response":{"output":[{"text":"摘要"}]}}` + "\n\n", true, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Unix(1, 0)
			var m StreamMetrics
			o := m.Start(base)
			var f providerEventFilter
			if _, err := f.pushWithScanner([]byte(tc.raw), o.Observe(tc.spec.newScanner())); err != nil {
				t.Fatal(err)
			}
			if tc.write {
				o.Written(base.Add(time.Second))
			}
			o.End(base.Add(10*time.Second), tc.aborted)
			var out gatewaystats.Snapshot
			m.Snapshot(base.Add(10*time.Second), &out)
			if out.TTFTSamples != tc.wantFirst || out.Interrupted != tc.wantInterrupt || out.Stalled != 0 || out.Streams != 1 {
				t.Fatalf("事件观测不符: %+v", out)
			}
		})
	}
}

func TestStreamMetricsWindowAndPercentile(t *testing.T) {
	var m StreamMetrics
	now := time.Unix(500, 0)
	for i := 1; i <= 20; i++ {
		first := now.Add(-59 * time.Second)
		o := m.Start(first.Add(-time.Duration(i) * time.Millisecond))
		var f providerEventFilter
		frames := o.Observe(NewOpenAIScanner())
		for j, raw := range []string{chatMetricDelta, chatMetricDelta + chatMetricDone} {
			if _, err := f.pushWithScanner([]byte(raw), frames); err != nil {
				t.Fatal(err)
			}
			o.Written(first.Add(time.Duration(j) * 999 * time.Millisecond))
		}
		o.End(now, false)
	}
	out := gatewaystats.Snapshot{Active: 7}
	m.Snapshot(now, &out)
	if out.TTFTP95Ms != 19 || out.TTFTSamples != 20 || out.Stalled != 0 || out.Streams != 20 || out.Interrupted != 0 {
		t.Fatalf("最近 60 秒分位数或停顿不符: %+v", out)
	}
	m.Snapshot(now.Add(time.Second), &out)
	if out.TTFTSamples != 0 || out.TTFTP95Ms != 0 || out.Streams != 20 {
		t.Fatalf("首字与结束应独立过期: %+v", out)
	}
	m.Snapshot(now.Add(time.Minute), &out)
	if out != (gatewaystats.Snapshot{Active: 7}) {
		t.Fatalf("未清空过期值或覆盖其他字段: %+v", out)
	}
	for i := 0; i < maxTTFTPerSecond+20; i++ {
		m.first(now.Add(time.Minute), 10*time.Millisecond)
	}
	m.first(now, time.Second)
	m.Snapshot(now.Add(time.Minute), &out)
	if out.TTFTSamples != maxTTFTPerSecond || out.TTFTP95Ms != 10 {
		t.Fatalf("上限或桶复用异常: %+v", out)
	}
}

func TestStreamMetricsStallThreshold(t *testing.T) {
	base := time.Unix(200, 0)
	var m StreamMetrics
	for _, gap := range []time.Duration{time.Second - time.Nanosecond, time.Second} {
		o := m.Start(base)
		frames := o.Observe(NewOpenAIScanner())
		var f providerEventFilter
		write := func(chunk string, elapsed time.Duration) {
			t.Helper()
			if _, err := f.pushWithScanner([]byte(chunk), frames); err != nil {
				t.Fatal(err)
			}
			o.Written(base.Add(elapsed))
		}
		write(chatMetricDelta, 0)
		write(": ping\n\ndata: "+`{"choices":[{"delta":{"role":"assistant","content":""}}]}`+"\n\n", gap/2)
		write(chatMetricDelta, gap)
		write(chatMetricDone, 5*time.Second)
		o.End(base.Add(6*time.Second), false)
	}
	var snapshot gatewaystats.Snapshot
	m.Snapshot(base.Add(6*time.Second), &snapshot)
	if snapshot.Streams != 2 || snapshot.Stalled != 1 || snapshot.Interrupted != 0 {
		t.Fatalf("完整一秒才计停顿，心跳和空帧不能重置计时: %+v", snapshot)
	}
}

func TestStreamMetricsConcurrentAndDisabled(t *testing.T) {
	var disabled *StreamMetrics
	base := time.Unix(1, 0)
	o := disabled.Start(base)
	s := NewOpenAIScanner()
	if o.Observe(s) != s {
		t.Fatal("禁用时不应装饰扫描器")
	}
	o.Written(base)
	o.End(base, true)
	var m StreamMetrics
	var wg sync.WaitGroup
	for i := range 256 {
		wg.Go(func() {
			o := m.Start(base)
			var f providerEventFilter
			if _, err := f.pushWithScanner([]byte(chatMetricDelta+chatMetricDone), o.Observe(NewOpenAIScanner())); err != nil {
				t.Error(err)
			}
			o.Written(base.Add(time.Millisecond))
			var snapshot gatewaystats.Snapshot
			m.Snapshot(base, &snapshot)
			o.End(base.Add(time.Second), i%2 == 0)
		})
	}
	wg.Wait()
	var snapshot gatewaystats.Snapshot
	m.Snapshot(base.Add(time.Second), &snapshot)
	if snapshot.Streams != 256 || snapshot.TTFTSamples != 256 || snapshot.Interrupted != 128 {
		t.Fatalf("并发丢失记录: %+v", snapshot)
	}
}

func BenchmarkStreamMetrics(b *testing.B) {
	for _, size := range []int{5, 512 * 1024} {
		name := "delta"
		if size > 5 {
			name = "large"
		}
		b.Run(name, func(b *testing.B) {
			var m StreamMetrics
			base := time.Unix(100, 0)
			o := m.Start(base)
			frames := o.Observe(NewOpenAIScanner())
			data := [][]byte{[]byte(`{"choices":[{"index":0,"delta":{"content":"` + strings.Repeat("x", size) + `"}}]}`)}
			b.ReportAllocs()
			b.SetBytes(int64(len(data[0])))
			for b.Loop() {
				frames.ConsumeFrame(nil, data)
				o.Written(base)
			}
		})
	}
}
