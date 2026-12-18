package gwapp

import (
	"bytes"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/gatewaystats"
)

const maxTTFTPerSecond = 16_384

// StreamMetrics 仅保存近一分钟的秒桶，不保存请求或响应正文。
// 首字和结束可能相隔数分钟，必须分别按发生时刻入桶。
type StreamMetrics struct {
	mu      sync.Mutex
	buckets [60]streamBucket
}

type streamBucket struct {
	second                              int64
	ttft                                []uint32
	seen, streams, stalled, interrupted int
}

// 调用方持有 m.mu。极晚到达的旧事件不能覆盖已复用的槽。
func (m *StreamMetrics) bucket(now time.Time) *streamBucket {
	sec := now.Unix()
	n := int64(len(m.buckets))
	b := &m.buckets[(sec%n+n)%n]
	if b.second != sec {
		if b.second > sec && (b.seen > 0 || b.streams > 0) {
			return nil
		}
		*b = streamBucket{second: sec, ttft: b.ttft[:0]}
	}
	return b
}

func (m *StreamMetrics) first(now time.Time, elapsed time.Duration) {
	ms := uint32(min(int64(math.MaxUint32), max(0, elapsed.Milliseconds())))
	m.mu.Lock()
	defer m.mu.Unlock()
	if b := m.bucket(now); b != nil {
		b.seen++
		if len(b.ttft) < maxTTFTPerSecond {
			b.ttft = append(b.ttft, ms)
		} else if i := rand.IntN(b.seen); i < len(b.ttft) {
			// 超过上限采用蓄水池抽样，避免只保留突发波次最前面的请求。
			b.ttft[i] = ms
		}
	}
}

// Snapshot 覆盖本指标的五个字段。排序移到锁外，写流不等待分位数计算。
func (m *StreamMetrics) Snapshot(now time.Time, out *gatewaystats.Snapshot) {
	if out == nil {
		return
	}
	out.TTFTP95Ms, out.TTFTSamples = 0, 0
	out.Streams, out.Stalled, out.Interrupted = 0, 0, 0
	if m == nil {
		return
	}
	sec := now.Unix()
	current := func(b *streamBucket) bool {
		age := sec - b.second
		return age >= 0 && age < int64(len(m.buckets))
	}
	m.mu.Lock()
	for i := range m.buckets {
		b := &m.buckets[i]
		if current(b) {
			out.TTFTSamples += len(b.ttft)
			out.Streams += b.streams
			out.Stalled += b.stalled
			out.Interrupted += b.interrupted
		}
	}
	samples := make([]uint32, 0, out.TTFTSamples)
	for i := range m.buckets {
		if b := &m.buckets[i]; current(b) {
			samples = append(samples, b.ttft...)
		}
	}
	m.mu.Unlock()
	if n := len(samples); n > 0 {
		slices.Sort(samples)
		out.TTFTP95Ms = int64(samples[(95*n+99)/100-1])
	}
}

type StreamObservation struct {
	metrics                                     *StreamMetrics
	mu                                          sync.Mutex
	scanner                                     streamScanner
	start, last                                 time.Time
	pending                                     streamSignals
	hasFirst, stalled, completed, failed, ended bool
}

type streamSignals struct {
	content, complete, failed bool
}

func (m *StreamMetrics) Start(start time.Time) *StreamObservation {
	if m == nil {
		return nil
	}
	return &StreamObservation{metrics: m, start: start}
}

// Observe 在已有过滤器内复用完整的多行事件。原扫描器仍是用量的唯一来源。
func (o *StreamObservation) Observe(scanner streamScanner) sseFrameConsumer {
	if o == nil {
		return scanner
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.scanner = scanner
	return o
}

func (o *StreamObservation) ConsumeFrame(event []byte, lines [][]byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	before := o.scanner.Dropped()
	o.scanner.ConsumeFrame(event, lines)
	if o.ended || o.completed || o.failed || o.pending.failed || o.pending.complete || o.scanner.Dropped() != before {
		return
	}
	// 过滤器对错误事件会重写正文，绝不能将其计作成功输出。
	p := bytes.TrimSpace(ssePayload(lines))
	if bytes.Equal(event, bErrorWord) || bytes.Equal(event, bResponseFailed) || streamHasError(p) {
		o.pending.failed = true
		return
	}
	switch s := o.scanner.(type) {
	case *OpenAIScanner:
		o.pending.complete = s.terminal
		if !s.terminal && !o.pending.content {
			choices := streamField(p, "choices")
			if len(choices) > 0 && choices[0] == '[' {
				for item := bytes.TrimSpace(choices[1:]); len(item) > 0 && item[0] != ']'; item = streamNext(item) {
					if streamNonempty(streamField(streamField(item, "delta"), "content")) {
						o.pending.content = true
						break
					}
				}
			}
		}
	case *AnthropicScanner:
		o.pending.complete = s.terminal
		kind := streamField(p, "type")
		if streamEqual(kind, "content_block_delta") || (kind == nil && string(event) == "content_block_delta") {
			delta := streamField(p, "delta")
			if streamEqual(streamField(delta, "type"), "text_delta") && streamNonempty(streamField(delta, "text")) {
				o.pending.content = true
			}
		} else if streamEqual(kind, "content_block_start") || (kind == nil && string(event) == "content_block_start") {
			block := streamField(p, "content_block")
			if streamEqual(streamField(block, "type"), "text") && streamNonempty(streamField(block, "text")) {
				o.pending.content = true
			}
		}
	case *ResponsesScanner:
		// 计量将 failed/incomplete 也视为终态；只有 completed 表示正常交付。
		kind := streamField(p, "type")
		if s.terminal {
			o.pending.complete = streamEqual(kind, "response.completed")
			o.pending.failed = !o.pending.complete
		} else if streamEqual(kind, "response.output_text.delta") && streamNonempty(streamField(p, "delta")) {
			o.pending.content = true
		}
	}
}

// Written 仅在本批写出成功后调用，同批的多条内容帧共用一个时刻。
// 首字前的排队和末内容后的结算不属于内容帧间停顿。
func (o *StreamObservation) Written(now time.Time) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ended {
		return
	}
	if o.pending.content {
		if !o.hasFirst {
			o.metrics.first(now, now.Sub(o.start))
			o.hasFirst = true
		} else if now.Sub(o.last) >= time.Second {
			o.stalled = true
		}
		o.last = now
	}
	o.completed = o.completed || o.pending.complete
	o.failed = o.failed || o.pending.failed
	o.pending = streamSignals{}
}

func (o *StreamObservation) End(now time.Time, interrupted bool) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ended {
		return
	}
	o.ended = true
	m := o.metrics
	m.mu.Lock()
	defer m.mu.Unlock()
	if b := m.bucket(now); b != nil {
		b.streams++
		if o.stalled {
			b.stalled++
		}
		if interrupted || o.failed || !o.completed {
			b.interrupted++
		}
	}
}

// Usage 扫描器已校验 JSON。这里只沿目标路径取值的起始位置，保留其后缀；
// 不将整帧或超长文本反序列化，也不在流上持有正文切片。
func streamField(p []byte, key string) []byte {
	if len(p) == 0 || p[0] != '{' {
		return nil
	}
	for pair := bytes.TrimSpace(p[1:]); len(pair) > 0 && pair[0] == '"'; pair = streamNext(pair) {
		if streamEqual(pair, key) {
			if i := bytes.IndexByte(pair, ':'); i >= 0 {
				return bytes.TrimSpace(pair[i+1:])
			}
			return nil
		}
	}
	return nil
}

// 跳过字符串、内部对象和数组中的逗号，寻找同层下一字段或选项。
func streamNext(p []byte) []byte {
	depth := 0
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '"':
			for i++; i < len(p); i++ {
				if p[i] == '\\' {
					i++
				} else if p[i] == '"' {
					break
				}
			}
		case '[', '{':
			depth++
		case ']', '}':
			if depth == 0 {
				return nil
			}
			depth--
		case ',':
			if depth == 0 {
				return bytes.TrimSpace(p[i+1:])
			}
		}
	}
	return nil
}

func streamNonempty(p []byte) bool {
	return len(p) > 1 && p[0] == '"' && p[1] != '"'
}

func streamEqual(p []byte, want string) bool {
	if len(p) < len(want)+2 || p[0] != '"' {
		return false
	}
	if p[len(want)+1] == '"' && string(p[1:len(want)+1]) == want {
		return true
	}
	// 协议标识都是 ASCII，最多每个字节对应一个 Unicode 转义。
	p = p[:min(len(p), 6*len(want)+2)]
	if i := bytes.IndexByte(p[1:], '"'); i >= 0 && bytes.Contains(p[:i+2], []byte(`\u`)) {
		v, ok := readRawString(p[:i+2])
		return ok && v == want
	}
	return false
}

func streamHasError(p []byte) bool {
	if !possiblyContainsJSONMarker(p, `"error"`) {
		return false
	}
	nonNull := func(v []byte) bool { return len(v) > 0 && !bytes.HasPrefix(v, bNull) }
	return nonNull(streamField(p, "error")) || streamEqual(streamField(p, "type"), "error") ||
		nonNull(streamField(streamField(p, "response"), "error"))
}
