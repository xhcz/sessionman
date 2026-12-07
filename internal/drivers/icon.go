package drivers

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/xhcz/sessionman/internal/runtime"
)

// agentColors are xterm-256 indexes so the TUI can render them as ANSI colours.
var agentColors = map[string]int{
	"agy":    111,
	"claude": 208,
	"codex":  42,
	"dsh":    33,
	"pi":     201,
}

// AgentColor returns the agent's xterm-256 colour index, or 0 when it has none.
func AgentColor(id string) int {
	return agentColors[id]
}

// Icon is an sm-authored monogram badge, deliberately not a vendor logo, as a
// data URI consumers can render directly.
func Icon(agent runtime.Agent) string {
	initial := strings.ToUpper(agent.Name[:1])
	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="%s"/><text x="32" y="43" text-anchor="middle" font-family="-apple-system,BlinkMacSystemFont,Helvetica,Arial,sans-serif" font-size="32" font-weight="700" fill="#ffffff">%s</text></svg>`, xtermHex(agent.Color), initial)
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))
}

// xtermHex converts an xterm-256 colour-cube index (16-231) to #rrggbb.
func xtermHex(index int) string {
	if index < 16 || index > 231 {
		return "#808080"
	}
	levels := []int{0, 95, 135, 175, 215, 255}
	cube := index - 16
	return fmt.Sprintf("#%02x%02x%02x", levels[cube/36], levels[cube/6%6], levels[cube%6])
}
