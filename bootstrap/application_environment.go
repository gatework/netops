package bootstrap

import (
	"context"

	"go.yaml.in/yaml/v3"
)

// ApplicationEnvironment resolves a native operator's environment and its source,
// including the default named in the application's own settings file.
func (e Env) ApplicationEnvironment(ctx context.Context, explicit string) (string, string, *Environment, error) {
	var settings struct{ Environment string }
	if explicit == "" && e.Environ["GATEWORK_ENVIRONMENT"] == "" {
		doc, err := e.ReadSettings(ctx, "", false)
		if err != nil {
			return "", "", nil, err
		}
		if err := yaml.Unmarshal(doc.Body, &settings); err != nil {
			return "", "", nil, err
		}
	}
	return e.SuiteProfile(ctx, explicit, settings.Environment)
}
