package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// initializeUserConfiguration creates active configuration on first run only.
// Examples are read-only distribution defaults; existing files, even malformed
// ones, are never replaced. An invalid active file is reported by its normal
// loader so users can recover their own data.
func initializeUserConfiguration(configPath, modelsPath string) error {
	for _, item := range []struct {
		active   string
		example  string
		identity string
	}{
		{configPath, "config.example.json", agentGOFileConfig},
		{modelsPath, "models.example.json", agentGOFileModels},
	} {
		if err := initializeUserConfigFile(item.active, item.example, item.identity); err != nil {
			return err
		}
	}
	return nil
}

// initializeUserConfigFile uses exclusive creation so neither upgrades nor
// concurrent startup can overwrite a user's active configuration.
func initializeUserConfigFile(activePath, examplePath, expectedIdentity string) error {
	if _, err := os.Lstat(activePath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect %s: %w", activePath, err)
	}

	data, err := os.ReadFile(examplePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s is missing and %s was not found; restore the distribution example (or your saved active file)", activePath, examplePath)
		}
		return fmt.Errorf("read %s: %w", examplePath, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return fmt.Errorf("invalid %s: expected a JSON object", examplePath)
	}
	var identity string
	if err := json.Unmarshal(fields["agentgo_file"], &identity); err != nil || identity != expectedIdentity {
		return fmt.Errorf("invalid %s: expected agentgo_file %q", examplePath, expectedIdentity)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return fmt.Errorf("invalid %s: empty example", examplePath)
	}

	file, err := os.OpenFile(activePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil // Another startup created it; do not modify it.
	}
	if err != nil {
		return fmt.Errorf("create %s: %w", activePath, err)
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(activePath)
		return fmt.Errorf("initialize %s: %w", activePath, err)
	}
	return nil
}
