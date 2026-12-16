package subagents

import (
	"bytes"
	"encoding/json"
	"math"
	"math/bits"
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

// ContextNotifyStep returns the highest context notification milestone reached.
// It returns (0, 0) below 120% or when threshold is disabled (<= 0),
// (1, 120) from 120% to below 300%, (2, 300) from 300% to below 1000%,
// and (3, 1000) at 1000% or above.
func ContextNotifyStep(tokens, threshold int) (step int, milestonePct int) {
	if threshold <= 0 || tokens < threshold {
		return 0, 0
	}
	used, optimal := int64(tokens), int64(threshold)
	// used*5 >= optimal*6 iff used-optimal >= ceil(optimal/5).
	// Compare without multiplying either token count to avoid overflow.
	if used-optimal < (optimal-1)/5+1 {
		return 0, 0
	}
	switch ratio := used / optimal; {
	case ratio >= 10:
		return 3, 1000
	case ratio >= 3:
		return 2, 300
	default:
		return 1, 120
	}
}

// ContextUsagePercent returns floor(tokens * 100 / threshold) without
// overflowing intermediate multiplication. Returns 0 when tokens <= 0 or
// threshold <= 0, and saturates at math.MaxInt if the percentage itself
// exceeds math.MaxInt.
func ContextUsagePercent(tokens, threshold int) int {
	if tokens <= 0 || threshold <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(tokens), 100)
	den := uint64(threshold)
	if hi >= den {
		return math.MaxInt
	}
	q, _ := bits.Div64(hi, lo, den)
	if q > uint64(math.MaxInt) {
		return math.MaxInt
	}
	return int(q)
}
