package drivers

import (
	"context"
	"encoding/json"
	"os"
	"slices"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/runtime"
)

// Catalog gives every agent's model list the same guarantees so consumers
// need no agent-specific defaults: one recommended model, and a default
// effort inside each model's effort list.
type Catalog struct {
	Agent  string
	Driver runtime.ModelDriver
}

func (c Catalog) ListModels(ctx context.Context, runner runtime.Runner) ([]runtime.Model, error) {
	models, err := c.Driver.ListModels(ctx, runner)
	if err != nil {
		return nil, err
	}
	return normalizeModels(c.Agent, models), nil
}

func normalizeModels(agent string, models []runtime.Model) []runtime.Model {
	if len(models) == 0 {
		return models
	}
	recommended := -1
	for i := range models {
		model := &models[i]
		if model.Recommended {
			if recommended >= 0 {
				model.Recommended = false
			} else {
				recommended = i
			}
		}
		if len(model.Efforts) == 0 {
			model.DefaultEffort = ""
			continue
		}
		chosen := model.DefaultEffort
		if chosen == "" {
			chosen = agentparams.Agents[agent].DefaultEffort
		}
		model.DefaultEffort = pickEffort(model.Efforts, chosen)
	}
	if recommended < 0 {
		models[0].Recommended = true
	}
	return models
}

func pickEffort(efforts []string, chosen string) string {
	if chosen != "" && slices.Contains(efforts, chosen) {
		return chosen
	}
	if slices.Contains(efforts, "medium") {
		return "medium"
	}
	return efforts[0]
}

// readSettings decodes an agent's native JSON settings file; a missing or
// unreadable file means the agent has no native default to report.
func readSettings(path string, target any) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return json.Unmarshal(raw, target) == nil
}
