package gwapp

import (
	"bytes"
	"encoding/json"
	"errors"
)

const publicProviderFailure = "模型服务暂时不可用，请稍后重试"

var (
	bEventPrefix    = []byte("event:")
	bDataPrefix     = []byte("data:")
	bErrorWord      = []byte("error")
	bKeepAliveFrame = []byte(": keep-alive\n\n")
)

type sseFrameConsumer interface {
	ConsumeFrame(eventName []byte, dataLines [][]byte)
}

// 仅删除已识别的协议错误信息，成功内容和合法 usage 保持原样。
// 上游错误可能包含渠道名称、地址或凭据，替换密钥子串不足以保护这些信息。
func publicProviderPayload(raw []byte, errorEvent bool) []byte {
	if !errorEvent && !possiblyContainsJSONMarker(raw, `"error"`, "response.failed") {
		return raw
	}
	body, _ := rawJSONObject(raw)
	response, _ := rawJSONObject(body["response"])
	kind, _ := readRawString(body["type"])
	failed := rawNonNull(body["error"]) || kind == "error" || kind == "response.failed" || rawNonNull(response["error"])
	if !errorEvent && !failed {
		return raw
	}
	errBody := map[string]any{"type": "api_error", "code": "upstream_error", "message": publicProviderFailure}
	result := map[string]any{"error": errBody}
	if kind == "error" {
		result["type"] = "error"
	}
	if objectType, _ := readRawString(body["object"]); response != nil || objectType == "response" {
		source := response
		if source == nil {
			source = body
		}
		clean := map[string]any{"error": errBody}
		for _, key := range []string{"id", "object", "created_at", "status", "model", "output", "usage"} {
			if value, ok := source[key]; ok {
				clean[key] = value
			}
		}
		if response != nil {
			result = map[string]any{"type": kind, "response": clean}
			if sequence, ok := body["sequence_number"]; ok {
				result["sequence_number"] = sequence
			}
		} else {
			result = clean
		}
	}
	encoded, _ := json.Marshal(result)
	return encoded
}

type providerEventFilter struct {
	pending      []byte
	dataLinesBuf [][]byte
	payloadBuf   []byte
	visibleBuf   []byte
}

// 转发侧兼容 LF、CRLF、CR 以及混合换行分隔符；扫描到第一处就停止。
func providerEventBoundary(buf []byte, start int) (int, int) {
	for i := start; i+1 < len(buf); i++ {
		if buf[i] == '\n' {
			if buf[i+1] == '\n' {
				return i, 2
			}
			if buf[i+1] == '\r' && i+2 < len(buf) && buf[i+2] == '\n' {
				return i, 3
			}
		} else if buf[i] == '\r' {
			if buf[i+1] == '\r' {
				return i, 2
			}
			if buf[i+1] == '\n' {
				if i+2 < len(buf) && buf[i+2] == '\n' {
					return i, 3
				}
				if i+3 < len(buf) && buf[i+2] == '\r' && buf[i+3] == '\n' {
					return i, 4
				}
			}
		}
	}
	return -1, 0
}

func (f *providerEventFilter) push(raw []byte) ([]byte, error) {
	return f.pushWithScanner(raw, nil)
}

// pushWithScanner 合并 SSE 切帧、usage 采集与供应商错误脱敏为单遍字节处理：
// 直接在 []byte 上按行切片，零 string 拷贝、零 strings.ReplaceAll；正常 delta 帧零 json.Unmarshal。
func (f *providerEventFilter) pushWithScanner(raw []byte, scanner sseFrameConsumer) ([]byte, error) {
	start := max(0, len(f.pending)-3)
	if len(f.pending) > 0 {
		f.pending = append(f.pending, raw...)
		raw = f.pending
	}
	var out []byte
	for {
		end, width := providerEventBoundary(raw, start)
		if end < 0 {
			if len(raw) > maxSSEBufferChars {
				return nil, errors.New("upstream_event_too_large")
			}
			// 上游复用读取缓冲区，只有未完帧需要跨调用持有副本。
			f.pending = append(f.pending[:0], raw...)
			return out, nil
		}
		if end > maxSSEBufferChars {
			return nil, errors.New("upstream_event_too_large")
		}
		if out == nil {
			out = make([]byte, 0, len(raw))
		}
		frame := raw[:end+width]
		body := raw[:end]

		var eventName []byte
		f.dataLinesBuf = f.dataLinesBuf[:0]
		hasComment := false
		// 单遍扫描帧内各行（兼容 \r\n、\n、\r）。
		for pos := 0; pos <= len(body); {
			lineEnd := pos
			nextPos := len(body) + 1
			for j := pos; j < len(body); j++ {
				if body[j] == '\n' {
					lineEnd = j
					nextPos = j + 1
					break
				}
				if body[j] == '\r' {
					lineEnd = j
					if j+1 < len(body) && body[j+1] == '\n' {
						nextPos = j + 2
					} else {
						nextPos = j + 1
					}
					break
				}
				lineEnd = j + 1
			}
			line := body[pos:lineEnd]
			pos = nextPos
			if len(line) > 0 && line[0] == ':' {
				hasComment = true
				continue
			}
			if bytes.HasPrefix(line, bDataPrefix) {
				val := line[len(bDataPrefix):]
				if len(val) > 0 && val[0] == ' ' {
					val = val[1:]
				}
				f.dataLinesBuf = append(f.dataLinesBuf, val)
			} else if bytes.Equal(line, []byte("data")) {
				f.dataLinesBuf = append(f.dataLinesBuf, nil)
			} else if bytes.HasPrefix(line, bEventPrefix) {
				eventName = bytes.TrimSpace(line[len(bEventPrefix):])
			}
		}

		errorEvent := bytes.Equal(eventName, bErrorWord) || bytes.Equal(eventName, bResponseFailed)
		var payload []byte
		if len(f.dataLinesBuf) == 1 {
			payload = f.dataLinesBuf[0]
		} else if len(f.dataLinesBuf) > 1 {
			f.payloadBuf = f.payloadBuf[:0]
			for i, dl := range f.dataLinesBuf {
				if i > 0 {
					f.payloadBuf = append(f.payloadBuf, '\n')
				}
				f.payloadBuf = append(f.payloadBuf, dl...)
			}
			payload = f.payloadBuf
			// 计量和脱敏必须读取同一份完整事件，复用已拼好的多行 payload。
			f.dataLinesBuf = f.dataLinesBuf[:1]
			f.dataLinesBuf[0] = payload
		}
		if scanner != nil {
			scanner.ConsumeFrame(eventName, f.dataLinesBuf)
		}

		var clean []byte
		rewritten := false
		if errorEvent || len(payload) > 0 {
			clean = publicProviderPayload(payload, errorEvent)
			rewritten = !bytes.Equal(clean, payload)
		}
		if !rewritten {
			if hasComment {
				// SSE 注释可能携带渠道 banner；只保留中性心跳和实际协议字段。
				f.visibleBuf = f.visibleBuf[:0]
				for pos := 0; pos <= len(body); {
					lineEnd := pos
					nextPos := len(body) + 1
					for j := pos; j < len(body); j++ {
						if body[j] == '\n' {
							lineEnd = j
							nextPos = j + 1
							break
						}
						if body[j] == '\r' {
							lineEnd = j
							if j+1 < len(body) && body[j+1] == '\n' {
								nextPos = j + 2
							} else {
								nextPos = j + 1
							}
							break
						}
						lineEnd = j + 1
					}
					line := body[pos:lineEnd]
					pos = nextPos
					if len(line) > 0 && line[0] == ':' {
						continue
					}
					if len(f.visibleBuf) > 0 {
						f.visibleBuf = append(f.visibleBuf, '\n')
					}
					f.visibleBuf = append(f.visibleBuf, line...)
				}
				if len(bytes.TrimSpace(f.visibleBuf)) == 0 {
					out = append(out, bKeepAliveFrame...)
				} else {
					out = append(out, f.visibleBuf...)
					out = append(out, '\n', '\n')
				}
			} else {
				out = append(out, frame...)
			}
		} else {
			if len(eventName) > 0 {
				out = append(out, "event: "...)
				if bytes.Equal(eventName, bResponseFailed) {
					out = append(out, bResponseFailed...)
				} else {
					out = append(out, bErrorWord...)
				}
				out = append(out, '\n')
			}
			out = append(out, "data: "...)
			out = append(out, clean...)
			out = append(out, '\n', '\n')
		}
		raw = raw[end+width:]
		start = 0
	}
}
