package subagents

import (
	"bytes"
	"encoding/json"
)

// ExtractContextTokens extracts the current single-request context window token
// count reported by each native headless backend. Returns (0, false) when the
// payload is empty, null, malformed, or contains no recognized positive token
// count.
func ExtractContextTokens(agent string, raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '{' {
		return 0, false
	}
	switch agent {
	case "claude":
		return extractClaudeContextTokens(trimmed)
	case "codex":
		return extractCodexContextTokens(trimmed)
	case "pi":
		return extractPiContextTokens(trimmed)
	case "agy":
		return extractAgyContextTokens(trimmed, true)
	default:
		return 0, false
	}
}

func extractClaudeContextTokens(raw []byte) (int, bool) {
	var u struct {
		InputTokens              int `json:"input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		OutputTokens             int `json:"output_tokens"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return 0, false
	}
	total := nonNeg(u.InputTokens) + nonNeg(u.CacheCreationInputTokens) + nonNeg(u.CacheReadInputTokens) + nonNeg(u.OutputTokens)
	if total <= 0 {
		return 0, false
	}
	return total, true
}

func extractCodexContextTokens(raw []byte) (int, bool) {
	// OpenAI / Codex inputTokens already includes cachedInputTokens; do NOT
	// double-count cachedInputTokens.
	var u struct {
		TotalTokens  int `json:"totalTokens"`
		InputTokens  int `json:"inputTokens"`
		OutputTokens int `json:"outputTokens"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return 0, false
	}
	if u.TotalTokens > 0 {
		return u.TotalTokens, true
	}
	total := nonNeg(u.InputTokens) + nonNeg(u.OutputTokens)
	if total <= 0 {
		return 0, false
	}
	return total, true
}

func extractPiContextTokens(raw []byte) (int, bool) {
	var u struct {
		TotalTokens int `json:"totalTokens"`
		Input       int `json:"input"`
		CacheRead   int `json:"cacheRead"`
		CacheWrite  int `json:"cacheWrite"`
		Output      int `json:"output"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return 0, false
	}
	if u.TotalTokens > 0 {
		return u.TotalTokens, true
	}
	total := nonNeg(u.Input) + nonNeg(u.CacheRead) + nonNeg(u.CacheWrite) + nonNeg(u.Output)
	if total <= 0 {
		return 0, false
	}
	return total, true
}

func extractAgyContextTokens(raw []byte, allowPrompts bool) (int, bool) {
	var u struct {
		Used          int               `json:"used"`
		TotalTokens   int               `json:"totalTokens"`
		TotalTokensSN int               `json:"total_tokens"`
		InputTokens   int               `json:"inputTokens"`
		OutputTokens  int               `json:"outputTokens"`
		InputTokensSN int               `json:"input_tokens"`
		OutputTokenSN int               `json:"output_tokens"`
		Prompts       []json.RawMessage `json:"prompts"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return 0, false
	}
	if u.Used > 0 {
		return u.Used, true
	}
	if u.TotalTokens > 0 {
		return u.TotalTokens, true
	}
	if u.TotalTokensSN > 0 {
		return u.TotalTokensSN, true
	}
	if sum := nonNeg(u.InputTokens) + nonNeg(u.OutputTokens); sum > 0 {
		return sum, true
	}
	if sum := nonNeg(u.InputTokensSN) + nonNeg(u.OutputTokenSN); sum > 0 {
		return sum, true
	}
	if allowPrompts && len(u.Prompts) > 0 {
		for i := len(u.Prompts) - 1; i >= 0; i-- {
			elem := bytes.TrimSpace(u.Prompts[i])
			if len(elem) == 0 || elem[0] != '{' {
				continue
			}
			var wrapper struct {
				Usage json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(elem, &wrapper) == nil {
				usage := bytes.TrimSpace(wrapper.Usage)
				if len(usage) > 0 && usage[0] == '{' {
					if tokens, ok := extractAgyContextTokens(usage, false); ok {
						return tokens, true
					}
				}
			}
			if tokens, ok := extractAgyContextTokens(elem, false); ok {
				return tokens, true
			}
		}
	}
	return 0, false
}

func nonNeg(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

// ContextNotifyStep returns the +20% notification step and milestone percentage
// for tokens relative to threshold:
//   - threshold <= 0 or tokens < threshold -> (0, 0)
//   - 100% <= pct < 120% -> (1, 100)
//   - 120% <= pct < 140% -> (2, 120)
//   - 140% <= pct < 160% -> (3, 140)
//   - etc.
func ContextNotifyStep(tokens, threshold int) (step int, milestonePct int) {
	if threshold <= 0 || tokens < threshold {
		return 0, 0
	}
	step = 1 + int((int64(tokens)-int64(threshold))*5/int64(threshold))
	milestonePct = 100 + (step-1)*20
	return step, milestonePct
}
