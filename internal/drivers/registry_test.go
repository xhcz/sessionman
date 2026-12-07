package drivers

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/xhcz/sessionman/internal/runtime"
)

func TestRegistryPreferenceOrderRouteAndIcon(t *testing.T) {
	var ids []string
	for _, agent := range NewRegistry().All() {
		ids = append(ids, agent.ID)
		route := slices.Contains(agent.Capabilities, runtime.CapabilityRoute)
		if route != (agent.ID != "dsh") {
			t.Fatalf("%s route capability = %v", agent.ID, route)
		}
		encoded, ok := strings.CutPrefix(Icon(agent), "data:image/svg+xml;base64,")
		if !ok {
			t.Fatalf("%s icon is not an SVG data URI", agent.ID)
		}
		svg, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(svg), `fill="`+xtermHex(AgentColor(agent.ID))+`"`) || !strings.Contains(string(svg), ">"+strings.ToUpper(agent.Name[:1])+"</text>") {
			t.Fatalf("%s icon = %s", agent.ID, svg)
		}
	}
	if want := []string{"agy", "codex", "claude", "pi", "dsh"}; !slices.Equal(ids, want) {
		t.Fatalf("registry order = %v, want %v", ids, want)
	}
	if got := xtermHex(208); got != "#ff8700" {
		t.Fatalf("xtermHex(208) = %s", got)
	}
}
