package runtime

import "github.com/xhcz/sessionman/internal/nativedirs"

// ApplyDirs changes only the child environment so embedded callers keep their own directories.
func ApplyDirs(plan *CommandPlan, sessionDir, configDir string) error {
	if sessionDir == "" && configDir == "" {
		return nil
	}
	ad, err := nativedirs.Resolve(plan.Agent, nativedirs.Dirs{SessionDir: sessionDir, ConfigDir: configDir})
	if err != nil {
		return err
	}
	if err := nativedirs.Prepare(ad); err != nil {
		return err
	}
	if plan.Env == nil {
		plan.Env = map[string]string{}
	}
	for k, v := range nativedirs.MergeEnv(ad) {
		plan.Env[k] = v
	}
	if sessionDir != "" {
		plan.Env["SM_SESSION_DIR"] = sessionDir
	}
	if configDir != "" {
		plan.Env["SM_CONFIG_DIR"] = configDir
	}
	if len(ad.Args) > 0 {
		plan.Args = append(append([]string(nil), ad.Args...), plan.Args...)
	}
	return nil
}
