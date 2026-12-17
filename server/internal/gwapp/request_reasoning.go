package gwapp

import (
	"bytes"
	"encoding/json"
	"math"
)

// 只观测实际请求参数；预算和模型名称不能证明某个语义档位，也不证明供应商已执行。
func requestReasoning(spec protocolSpec, body map[string]json.RawMessage) (string, *int64) {
	readEffort := func(effort string) string {
		if len(effort) == 0 || len(effort) > 64 {
			return ""
		}
		for _, char := range effort {
			if !((char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '_' || char == '-') {
				return ""
			}
		}
		return effort
	}
	var effort string
	if spec.routePath == "/v1/responses" {
		if raw := bytes.TrimSpace(body["reasoning"]); len(raw) > 0 && raw[0] == '{' {
			var r struct {
				Effort string `json:"effort"`
			}
			if json.Unmarshal(raw, &r) == nil {
				effort = readEffort(r.Effort)
			}
		}
		return effort, nil
	}
	if spec.family == "anthropic" {
		if raw := bytes.TrimSpace(body["output_config"]); len(raw) > 0 && raw[0] == '{' {
			var o struct {
				Effort string `json:"effort"`
			}
			if json.Unmarshal(raw, &o) == nil {
				effort = readEffort(o.Effort)
			}
		}
	} else {
		if rawEffort, ok := readRawString(body["reasoning_effort"]); ok {
			effort = readEffort(rawEffort)
		}
	}
	rawThinking := bytes.TrimSpace(body["thinking"])
	if len(rawThinking) == 0 || rawThinking[0] != '{' {
		return effort, nil
	}
	var thinking struct {
		Type         string          `json:"type"`
		BudgetTokens json.RawMessage `json:"budget_tokens"`
	}
	if json.Unmarshal(rawThinking, &thinking) != nil {
		return effort, nil
	}
	mode := thinking.Type
	if mode != "enabled" && mode != "disabled" && mode != "adaptive" {
		return effort, nil
	}
	if effort == "" {
		effort = mode
	}
	if mode == "disabled" {
		return effort, nil
	}
	value, ok := readRawFloat64(thinking.BudgetTokens)
	if !ok || value <= 0 || value > 9007199254740991 || math.Trunc(value) != value {
		return effort, nil
	}
	budget := int64(value)
	return effort, &budget
}

func sourceAnalysisReasoning(spec protocolSpec, body map[string]json.RawMessage) string {
	effort, _ := requestReasoning(spec, body)
	if spec.routePath != "/v1/responses" {
		if rawThinking := bytes.TrimSpace(body["thinking"]); len(rawThinking) > 0 && rawThinking[0] == '{' {
			var thinking struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(rawThinking, &thinking) == nil && thinking.Type == "disabled" {
				return ""
			}
		}
		if rawBoolFalse(body["enable_thinking"]) {
			return ""
		}
	}
	return effort
}
