package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitializeUserConfigFileFromExample(t *testing.T) {
	root := t.TempDir()
	for _, item := range []struct{ active, example, identity, contents string }{
		{"config.json", "config.example.json", "config", `{"agentgo_file":"config","password":"","bind_host":"127.0.0.1"}`},
		{"models.json", "models.example.json", "models", `{"agentgo_file":"models","models":[]}`},
	} {
		t.Run(item.active, func(t *testing.T) {
			active := filepath.Join(root, item.active)
			example := filepath.Join(root, item.example)
			if err := os.WriteFile(example, []byte(item.contents), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := initializeUserConfigFile(active, example, item.identity); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(active)
			if err != nil || !bytes.Equal(got, []byte(item.contents)) {
				t.Fatalf("created file differs: %v", err)
			}
			if err := os.WriteFile(example, []byte(`{"agentgo_file":"`+item.identity+`","changed":true}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := initializeUserConfigFile(active, example, item.identity); err != nil {
				t.Fatal(err)
			}
			got, _ = os.ReadFile(active)
			if !bytes.Equal(got, []byte(item.contents)) {
				t.Fatal("existing configuration was overwritten")
			}
		})
	}
}

func TestInitializeUserConfigFileNeverFixesInvalidUserFile(t *testing.T) {
	root := t.TempDir()
	active := filepath.Join(root, "config.json")
	original := []byte(`{invalid user config`)
	if err := os.WriteFile(active, original, 0o600); err != nil {
		t.Fatal(err)
	}
	// Missing example must not matter if active file exists.
	if err := initializeUserConfigFile(active, filepath.Join(root, "missing.example.json"), "config"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(active)
	if !bytes.Equal(got, original) {
		t.Fatal("user file was modified")
	}
}

func TestInitializeUserConfigFileMissingOrInvalidExample(t *testing.T) {
	root := t.TempDir()
	active := filepath.Join(root, "models.json")
	example := filepath.Join(root, "models.example.json")
	if err := initializeUserConfigFile(active, example, "models"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unexpected missing example error: %v", err)
	}
	for _, text := range []string{`[]`, `{broken`, `{"agentgo_file":"config"}`} {
		if err := os.WriteFile(example, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := initializeUserConfigFile(active, example, "models"); err == nil {
			t.Fatalf("accepted invalid example %q", text)
		}
		if _, err := os.Stat(active); !os.IsNotExist(err) {
			t.Fatalf("active file created from bad example: %v", err)
		}
	}
}

func TestAgentGOUpdaterAcceptsTemplatesNotActiveFiles(t *testing.T) {
	for _, name := range []string{"config.example.json", "models.example.json"} {
		if !updateArchiveInstallable(name) {
			t.Fatalf("template %s excluded by updater", name)
		}
	}
	for _, name := range []string{"config.json", "models.json", "backup/config.json", "backup/models.json"} {
		if updateArchiveInstallable(name) {
			t.Fatalf("active user file %s installable", name)
		}
	}
}
