package gwapp

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

var (
	bDone           = []byte(`[DONE]`)
	bNull           = []byte(`null`)
	bMsgStart       = []byte(`message_start`)
	bMsgDelta       = []byte(`message_delta`)
	bMsgStop        = []byte(`message_stop`)
	bResponseFailed = []byte(`response.failed`)
)

func parseRawCount(raw json.RawMessage) (int64, bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false, false
	}
	// 存在于 JSON 对象中，但为 null/bool/array/object 时视为非法计数。
	var n float64
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, true, false
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return 0, true, false
		}
		n = parsed
	} else {
		parsed, err := strconv.ParseFloat(string(trimmed), 64)
		if err != nil {
			return 0, true, false
		}
		n = parsed
	}
	if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 9_007_199_254_740_991 || n != math.Trunc(n) {
		return 0, true, false
	}
	return int64(n), true, true
}

func parseAnthropicUsageRaw(raw json.RawMessage) (*UsageCounts, bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false, false
	}
	u, err := rawJSONObject(trimmed)
	if err != nil {
		return nil, false, false
	}
	inVal, hasIn, okIn := parseRawCount(u["input_tokens"])
	if hasIn && !okIn {
		return nil, false, false
	}
	outVal, hasOut, okOut := parseRawCount(u["output_tokens"])
	if hasOut && !okOut {
		return nil, false, false
	}
	crVal, hasCR, okCR := parseRawCount(u["cache_read_input_tokens"])
	if hasCR && !okCR {
		return nil, false, false
	}
	ccVal, hasCC, okCC := parseRawCount(u["cache_creation_input_tokens"])
	if hasCC && !okCC {
		return nil, false, false
	}
	if !hasIn && !hasOut && !hasCR && !hasCC {
		return nil, false, false
	}
	return &UsageCounts{
		InputTokens:         inVal,
		OutputTokens:        outVal,
		CacheReadTokens:     crVal,
		CacheCreationTokens: ccVal,
	}, hasIn && okIn, hasOut && okOut
}

func parseOpenAIUsageRaw(raw json.RawMessage) (UsageCounts, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return UsageCounts{}, false
	}
	u, err := rawJSONObject(trimmed)
	if err != nil {
		return UsageCounts{}, false
	}
	prompt, hasPrompt, okPrompt := parseRawCount(u["prompt_tokens"])
	completion, hasComp, okComp := parseRawCount(u["completion_tokens"])
	if !hasPrompt || !okPrompt || !hasComp || !okComp {
		return UsageCounts{}, false
	}
	hit, hasHit, okHit := parseRawCount(u["prompt_cache_hit_tokens"])
	if hasHit && !okHit {
		return UsageCounts{}, false
	}
	var cached int64
	if detailsRaw := bytes.TrimSpace(u["prompt_tokens_details"]); len(detailsRaw) > 0 && !bytes.Equal(detailsRaw, bNull) {
		if detailsRaw[0] != '{' {
			return UsageCounts{}, false
		}
		details, err := rawJSONObject(detailsRaw)
		if err != nil {
			return UsageCounts{}, false
		}
		c, hasC, okC := parseRawCount(details["cached_tokens"])
		if hasC && !okC {
			return UsageCounts{}, false
		}
		if c > prompt {
			return UsageCounts{}, false
		}
		cached = c
	}
	if hit > prompt {
		return UsageCounts{}, false
	}
	if cached == 0 {
		cached = hit
	}
	fresh := prompt - cached
	if fresh < 0 {
		fresh = 0
	}
	return UsageCounts{InputTokens: fresh, OutputTokens: completion, CacheReadTokens: cached}, true
}

func parseResponsesUsageRaw(raw json.RawMessage) *UsageCounts {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	u, err := rawJSONObject(trimmed)
	if err != nil {
		return nil
	}
	input, hasIn, okIn := parseRawCount(u["input_tokens"])
	output, hasOut, okOut := parseRawCount(u["output_tokens"])
	if !hasIn || !okIn || !hasOut || !okOut {
		return nil
	}
	var cached int64
	if detailsRaw := bytes.TrimSpace(u["input_tokens_details"]); len(detailsRaw) > 0 && !bytes.Equal(detailsRaw, bNull) {
		if detailsRaw[0] != '{' {
			return nil
		}
		details, err := rawJSONObject(detailsRaw)
		if err != nil {
			return nil
		}
		c, hasC, okC := parseRawCount(details["cached_tokens"])
		if hasC && !okC {
			return nil
		}
		if c > input {
			return nil
		}
		cached = c
	}
	fresh := input - cached
	if fresh < 0 {
		fresh = 0
	}
	return &UsageCounts{InputTokens: fresh, OutputTokens: output, CacheReadTokens: cached}
}

func parseUsageFromAnthropicBytes(raw []byte) *UsageCounts {
	if !possiblyContainsJSONMarker(raw, `"usage"`) {
		return nil
	}
	record, _ := rawJSONObject(raw)
	counts, hasIn, hasOut := parseAnthropicUsageRaw(record["usage"])
	if counts == nil || !hasIn || !hasOut {
		return nil
	}
	return counts
}

func parseUsageFromOpenAIBytes(raw []byte) *UsageCounts {
	if !possiblyContainsJSONMarker(raw, `"usage"`) {
		return nil
	}
	record, _ := rawJSONObject(raw)
	counts, ok := parseOpenAIUsageRaw(record["usage"])
	if !ok {
		return nil
	}
	return &counts
}

func parseUsageFromResponsesBytes(raw []byte) *UsageCounts {
	if !possiblyContainsJSONMarker(raw, `"usage"`) {
		return nil
	}
	record, _ := rawJSONObject(raw)
	response, _ := rawJSONObject(record["response"])
	return responsesUsageFromRaw(record, response)
}

func responsesUsageFromRaw(record, response map[string]json.RawMessage) *UsageCounts {
	usage := bytes.TrimSpace(record["usage"])
	if len(usage) == 0 || usage[0] != '{' {
		usage = response["usage"]
	}
	return parseResponsesUsageRaw(usage)
}

// usage.ts 的镜像:三协议的 usage 解析与 SSE 采集。
// 计费口径:OpenAI/Responses 的 prompt/input 是「含缓存」总量,
// fresh input = 总量 - 缓存读;Anthropic 的 input_tokens 不含缓存,直接采用。

const maxSSEBufferChars = 1_000_000

type UsageCounts struct {
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
}

// 供应商计数必须是安全非负整数；非法/缺失 usage 只采用先前合法观察值，没有则零扣并标记待核对。
func validCount(record map[string]any, key string, required bool) bool {
	value, ok := record[key]
	if !ok {
		return !required
	}
	var n float64
	switch v := value.(type) {
	case float64:
		n = v
	case string:
		var err error
		n, err = strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return false
		}
	default:
		return false
	}
	return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 && n <= 9_007_199_254_740_991 && n == math.Trunc(n)
}

func validOpenAIUsage(usage map[string]any) bool {
	if !validCount(usage, "prompt_tokens", true) || !validCount(usage, "completion_tokens", true) || !validCount(usage, "prompt_cache_hit_tokens", false) {
		return false
	}
	if raw, exists := usage["prompt_tokens_details"]; exists && raw != nil {
		details, ok := raw.(map[string]any)
		if !ok || !validCount(details, "cached_tokens", false) {
			return false
		}
		if readCount(details, "cached_tokens") > readCount(usage, "prompt_tokens") {
			return false
		}
	}
	return readCount(usage, "prompt_cache_hit_tokens") <= readCount(usage, "prompt_tokens")
}

// readCount:复刻 Number(value) → floor → >0 的口径。
func readCount(record map[string]any, key string) int64 {
	value, ok := record[key]
	if !ok {
		return 0
	}
	var numeric float64
	switch typed := value.(type) {
	case float64:
		numeric = typed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0
		}
		numeric = parsed
	default:
		return 0
	}
	if math.IsNaN(numeric) || math.IsInf(numeric, 0) || numeric <= 0 || numeric > 9_007_199_254_740_991 {
		return 0
	}
	return int64(math.Floor(numeric))
}

func countsFromUsageRecord(record map[string]any) *UsageCounts {
	for _, key := range []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"} {
		if !validCount(record, key, false) {
			return nil
		}
	}
	_, hasInput := record["input_tokens"]
	_, hasOutput := record["output_tokens"]
	_, hasCacheRead := record["cache_read_input_tokens"]
	_, hasCacheCreate := record["cache_creation_input_tokens"]
	if !hasInput && !hasOutput && !hasCacheRead && !hasCacheCreate {
		return nil
	}
	return &UsageCounts{
		InputTokens:         readCount(record, "input_tokens"),
		OutputTokens:        readCount(record, "output_tokens"),
		CacheReadTokens:     readCount(record, "cache_read_input_tokens"),
		CacheCreationTokens: readCount(record, "cache_creation_input_tokens"),
	}
}

func ParseUsageFromAnthropicJSON(body any) *UsageCounts {
	record, ok := body.(map[string]any)
	if !ok {
		return nil
	}
	usage, ok := record["usage"].(map[string]any)
	if !ok {
		return nil
	}
	if !validCount(usage, "input_tokens", true) || !validCount(usage, "output_tokens", true) {
		return nil
	}
	return countsFromUsageRecord(usage)
}

func countsFromOpenAIUsage(usage map[string]any) UsageCounts {
	prompt := readCount(usage, "prompt_tokens")
	completion := readCount(usage, "completion_tokens")
	var cached int64
	if details, ok := usage["prompt_tokens_details"].(map[string]any); ok {
		cached = readCount(details, "cached_tokens")
	}
	if cached == 0 {
		cached = readCount(usage, "prompt_cache_hit_tokens")
	}
	fresh := prompt - cached
	if fresh < 0 {
		fresh = 0
	}
	return UsageCounts{InputTokens: fresh, OutputTokens: completion, CacheReadTokens: cached}
}

func ParseUsageFromOpenAIJSON(body any) *UsageCounts {
	record, ok := body.(map[string]any)
	if !ok {
		return nil
	}
	usage, ok := record["usage"].(map[string]any)
	if !ok {
		return nil
	}
	if !validOpenAIUsage(usage) {
		return nil
	}
	counts := countsFromOpenAIUsage(usage)
	return &counts
}

func countsFromResponsesUsage(usage map[string]any) *UsageCounts {
	if !validCount(usage, "input_tokens", true) || !validCount(usage, "output_tokens", true) {
		return nil
	}
	if raw, exists := usage["input_tokens_details"]; exists && raw != nil {
		details, ok := raw.(map[string]any)
		if !ok || !validCount(details, "cached_tokens", false) || readCount(details, "cached_tokens") > readCount(usage, "input_tokens") {
			return nil
		}
	}
	_, hasInput := usage["input_tokens"]
	_, hasOutput := usage["output_tokens"]
	if !hasInput && !hasOutput {
		return nil
	}
	input := readCount(usage, "input_tokens")
	output := readCount(usage, "output_tokens")
	var cached int64
	if details, ok := usage["input_tokens_details"].(map[string]any); ok {
		cached = readCount(details, "cached_tokens")
	}
	fresh := input - cached
	if fresh < 0 {
		fresh = 0
	}
	return &UsageCounts{InputTokens: fresh, OutputTokens: output, CacheReadTokens: cached}
}

// ParseUsageFromResponsesJSON:非流式响应体或流式 terminal 事件(response.usage)归一处理。
func ParseUsageFromResponsesJSON(body any) *UsageCounts {
	record, ok := body.(map[string]any)
	if !ok {
		return nil
	}
	usage, ok := record["usage"].(map[string]any)
	if !ok {
		response, responseOK := record["response"].(map[string]any)
		if !responseOK {
			return nil
		}
		usage, ok = response["usage"].(map[string]any)
	}
	if !ok {
		return nil
	}
	return countsFromResponsesUsage(usage)
}

// ---- SSE 事件切分(公共:按空行切帧,buffer 上限 1MB,溢出计 dropped) ----

type sseSplitter struct {
	buffer     strings.Builder
	overflowed int64
	onEvent    func(raw string)
}

func newSSESplitter(onEvent func(raw string)) *sseSplitter {
	return &sseSplitter{onEvent: onEvent}
}

func (s *sseSplitter) push(chunk string) {
	pending := s.buffer.Len()
	if pending+len(chunk) > maxSSEBufferChars {
		s.overflowed++
		s.buffer.Reset()
		return
	}
	if pending > 0 {
		s.buffer.WriteString(chunk)
		chunk = s.buffer.String()
	}
	// 最长分隔符为 CRLF CRLF，旧缓冲只需回看末尾 3 字节。整帧就地切片，避免逐帧复制剩余内容。
	start := 0
	for i := max(0, pending-3); i+1 < len(chunk); i++ {
		if chunk[i] != '\n' {
			continue
		}
		next := i + 1
		if chunk[next] == '\r' {
			next++
		}
		if next < len(chunk) && chunk[next] == '\n' {
			s.onEvent(strings.TrimSuffix(chunk[start:i], "\r"))
			start = next + 1
			i = next
		}
	}
	if start > 0 {
		s.buffer.Reset()
	} else if pending > 0 {
		return
	}
	s.buffer.WriteString(chunk[start:])
}

func (s *sseSplitter) dropped() int64 { return s.overflowed }

// ---- OpenAI chat 扫描器(取最后一条 usage chunk) ----

type OpenAIScanner struct {
	usage     UsageCounts
	observed  bool
	terminal  bool
	malformed int64
	splitter  *sseSplitter
}

func NewOpenAIScanner() *OpenAIScanner {
	scanner := &OpenAIScanner{}
	scanner.splitter = newSSESplitter(func(rawEvent string) {
		for line := range strings.SplitSeq(rawEvent, "\n") {
			line = strings.TrimSuffix(line, "\r")
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			scanner.handleDataBytes([]byte(line[5:]))
		}
	})
	return scanner
}

func (s *OpenAIScanner) handleDataBytes(raw []byte) {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 {
		return
	}
	if bytes.Equal(data, bDone) {
		s.terminal = true
		return
	}
	// 非关键增量帧快路径：不含 "usage" 时跳过 json.Unmarshal，仅做零分配 json.Valid 维持坏帧计数语义。
	if !possiblyContainsJSONMarker(data, `"usage"`) {
		if !json.Valid(data) {
			s.malformed++
		}
		return
	}
	record, err := rawJSONObject(data)
	if err != nil {
		s.malformed++
		return
	}
	usageRaw := bytes.TrimSpace(record["usage"])
	if len(usageRaw) == 0 || usageRaw[0] != '{' {
		return
	}
	counts, ok := parseOpenAIUsageRaw(usageRaw)
	if !ok {
		s.malformed++
		return
	}
	s.usage = counts
	s.observed = true
}

func (s *OpenAIScanner) ConsumeFrame(_ []byte, dataLines [][]byte) {
	for _, line := range dataLines {
		s.handleDataBytes(line)
	}
}

func (s *OpenAIScanner) Push(chunk string)   { s.splitter.push(chunk) }
func (s *OpenAIScanner) Usage() UsageCounts  { return s.usage }
func (s *OpenAIScanner) UsageObserved() bool { return s.observed }
func (s *OpenAIScanner) UsageComplete() bool { return s.observed && s.terminal }
func (s *OpenAIScanner) Dropped() int64      { return s.malformed + s.splitter.dropped() }

// ---- Anthropic 扫描器(message_start 输入侧 + message_delta 累计输出) ----

type AnthropicScanner struct {
	inputObserved  bool
	outputObserved bool
	usage          UsageCounts
	observed       bool
	terminal       bool
	malformed      int64
	splitter       *sseSplitter
}

func NewAnthropicScanner() *AnthropicScanner {
	scanner := &AnthropicScanner{}
	scanner.splitter = newSSESplitter(func(rawEvent string) {
		scanner.handleRawEvent(rawEvent)
	})
	return scanner
}

func (s *AnthropicScanner) handleRawEvent(rawEvent string) {
	var eventName []byte
	var dataLines [][]byte
	for line := range strings.SplitSeq(rawEvent, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "event:") {
			eventName = bytes.TrimSpace([]byte(line[6:]))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, bytes.TrimLeft([]byte(line[5:]), " \t"))
		}
	}
	s.ConsumeFrame(eventName, dataLines)
}

func (s *AnthropicScanner) ConsumeFrame(eventName []byte, dataLines [][]byte) {
	if len(dataLines) == 0 {
		return
	}
	var data []byte
	if len(dataLines) == 1 {
		data = bytes.TrimLeft(dataLines[0], " \t")
	} else {
		total := len(dataLines) - 1
		for _, line := range dataLines {
			total += len(bytes.TrimLeft(line, " \t"))
		}
		joined := make([]byte, 0, total)
		for i, line := range dataLines {
			if i > 0 {
				joined = append(joined, '\n')
			}
			joined = append(joined, bytes.TrimLeft(line, " \t")...)
		}
		data = joined
	}
	if len(data) == 0 || bytes.Equal(data, bDone) {
		return
	}
	// 非关键帧快路径（content_block_delta/ping 等）：既非关键 event 名也不含关键 type 字串时跳过 json.Unmarshal。
	isKeyEvent := bytes.Equal(eventName, bMsgStart) || bytes.Equal(eventName, bMsgDelta) || bytes.Equal(eventName, bMsgStop)
	if !isKeyEvent && !possiblyContainsJSONMarker(data, "message_start", "message_delta", "message_stop") {
		if !json.Valid(data) {
			s.malformed++
		}
		return
	}
	record, err := rawJSONObject(data)
	if err != nil {
		s.malformed++
		return
	}
	kind, _ := readRawString(record["type"])
	if _, hasType := record["type"]; !hasType && record != nil {
		kind = string(eventName)
	}
	switch kind {
	case "message_stop":
		s.terminal = true
	case "message_start":
		message, _ := rawJSONObject(record["message"])
		counts, hasIn, _ := parseAnthropicUsageRaw(message["usage"])
		if counts != nil {
			s.usage = *counts
			s.observed = true
			s.inputObserved = hasIn
		}
	case "message_delta":
		counts, _, hasOut := parseAnthropicUsageRaw(record["usage"])
		if counts == nil {
			return
		}
		s.observed = true
		s.outputObserved = hasOut
		// message_delta 的 output_tokens 是累计值,直接覆盖;输入侧仅非零时更新。
		s.usage.OutputTokens = counts.OutputTokens
		if counts.InputTokens > 0 {
			s.usage.InputTokens = counts.InputTokens
		}
		if counts.CacheReadTokens > 0 {
			s.usage.CacheReadTokens = counts.CacheReadTokens
		}
		if counts.CacheCreationTokens > 0 {
			s.usage.CacheCreationTokens = counts.CacheCreationTokens
		}
	}
}

func (s *AnthropicScanner) Push(chunk string)   { s.splitter.push(chunk) }
func (s *AnthropicScanner) Usage() UsageCounts  { return s.usage }
func (s *AnthropicScanner) UsageObserved() bool { return s.observed }
func (s *AnthropicScanner) UsageComplete() bool {
	return s.inputObserved && s.outputObserved && s.terminal
}
func (s *AnthropicScanner) Dropped() int64 { return s.malformed + s.splitter.dropped() }

// ---- Responses 扫描器(terminal 事件携带累计 usage) ----

type ResponsesScanner struct {
	responseID string
	usage      UsageCounts
	observed   bool
	terminal   bool
	malformed  int64
	splitter   *sseSplitter
}

func NewResponsesScanner() *ResponsesScanner {
	scanner := &ResponsesScanner{}
	scanner.splitter = newSSESplitter(func(rawEvent string) {
		for line := range strings.SplitSeq(rawEvent, "\n") {
			line = strings.TrimSuffix(line, "\r")
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			scanner.handleDataBytes([]byte(line[5:]))
		}
	})
	return scanner
}

func (s *ResponsesScanner) handleDataBytes(raw []byte) {
	data := bytes.TrimSpace(raw)
	if len(data) == 0 || bytes.Equal(data, bDone) {
		return
	}
	// 非关键增量帧只做语法校验，usage 和 response 对象按解码后的字段名判断。
	if !possiblyContainsJSONMarker(data, `"usage"`, `"response"`, "response.completed", "response.incomplete", "response.failed") {
		if !json.Valid(data) {
			s.malformed++
		}
		return
	}
	record, err := rawJSONObject(data)
	if err != nil {
		s.malformed++
		return
	}
	response, _ := rawJSONObject(record["response"])
	if id, _ := readRawString(response["id"]); id != "" {
		s.responseID = id
	}
	switch kind, _ := readRawString(record["type"]); kind {
	case "response.completed", "response.incomplete", "response.failed":
		s.terminal = true
	}
	if counts := responsesUsageFromRaw(record, response); counts != nil {
		s.usage = *counts
		s.observed = true
	}
}

func (s *ResponsesScanner) ConsumeFrame(_ []byte, dataLines [][]byte) {
	for _, line := range dataLines {
		s.handleDataBytes(line)
	}
}

func (s *ResponsesScanner) Push(chunk string)   { s.splitter.push(chunk) }
func (s *ResponsesScanner) ResponseID() string  { return s.responseID }
func (s *ResponsesScanner) Usage() UsageCounts  { return s.usage }
func (s *ResponsesScanner) UsageObserved() bool { return s.observed }
func (s *ResponsesScanner) UsageComplete() bool { return s.observed && s.terminal }
func (s *ResponsesScanner) Dropped() int64      { return s.malformed + s.splitter.dropped() }
