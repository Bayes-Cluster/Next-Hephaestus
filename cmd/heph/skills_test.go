package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	root := newRoot()
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs(args)
	err := root.Execute()
	return output.String(), err
}

func TestSkillsLifecycle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if _, err := runCLI(t, "skills", "install"); err == nil || !strings.Contains(err.Error(), "--agent") {
		t.Fatalf("no detected agents: %v", err)
	}
	for _, parent := range []string{".claude", ".gemini"} {
		if err := os.Mkdir(filepath.Join(home, parent), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		args   []string
		action string
	}{
		{[]string{"install"}, "installed"},
		{[]string{"install", "-a", "claude-code,gemini", "-a", "gemini"}, "skipped"},
		{[]string{"uninstall", "-a", "all"}, "removed"},
		{[]string{"uninstall", "-a", "all"}, "skipped"},
	} {
		out, err := runCLI(t, append([]string{"--json", "skills"}, step.args...)...)
		if err != nil || !strings.Contains(out, `"action": "`+step.action+`"`) {
			t.Fatalf("%v: %s, %v", step.args, out, err)
		}
		gemini := filepath.Join(home, ".gemini/config/skills/next-hephaestus/SKILL.md")
		if step.args[0] == "install" {
			got, err := os.ReadFile(gemini)
			want, readErr := os.ReadFile("../../skills/next-hephaestus/SKILL.md")
			if err != nil || readErr != nil || !bytes.Equal(got, want) {
				t.Fatalf("Gemini skill differs from source: %v, %v", err, readErr)
			}
		} else if _, err := os.Stat(gemini); !os.IsNotExist(err) {
			t.Fatalf("skill still installed: %v", err)
		}
	}
}

func TestSkillsExplicitTargetsAndUpdates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if _, err := runCLI(t, "skills", "install", "-a", "codex,unknown"); err == nil {
		t.Fatal("accepted an unknown agent")
	}
	if _, err := os.Stat(filepath.Join(home, ".codex")); !os.IsNotExist(err) {
		t.Fatalf("invalid selection partially installed a skill: %v", err)
	}

	paths := map[string]string{
		"claude-code": filepath.Join(home, ".claude/skills/next-hephaestus/SKILL.md"),
		"codex":       filepath.Join(home, ".codex/skills/next-hephaestus/SKILL.md"),
		"gemini":      filepath.Join(home, ".gemini/config/skills/next-hephaestus/SKILL.md"),
	}
	out, err := runCLI(t, "skills", "install", "-a", "all", "--json")
	var results []struct{ Agent, Path, Action string }
	if err != nil || json.Unmarshal([]byte(out), &results) != nil || len(results) != len(paths) {
		t.Fatalf("install all: %s, %v", out, err)
	}
	for _, item := range results {
		if item.Path != paths[item.Agent] || item.Action != "installed" {
			t.Errorf("unexpected result: %+v", item)
		}
		if _, err := os.Stat(item.Path); err != nil {
			t.Error(err)
		}
		delete(paths, item.Agent)
	}
	codex := filepath.Join(home, ".codex/skills/next-hephaestus/SKILL.md")
	if err := os.WriteFile(codex, []byte("older skill"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "skills", "install", "-a", "codex", "--json")
	if err != nil || json.Unmarshal([]byte(out), &results) != nil || len(results) != 1 || results[0].Action != "updated" {
		t.Fatalf("update Codex: %s, %v", out, err)
	}
	updated, err := os.ReadFile(codex)
	source, readErr := os.ReadFile("../../skills/next-hephaestus/SKILL.md")
	if err != nil || readErr != nil || !bytes.Equal(updated, source) {
		t.Fatalf("updated skill differs from source: %v, %v", err, readErr)
	}
}

func TestConfigLifecycle(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, err := runCLI(t, "config", "set", "server=example.com///", "default_flavor=cpu-small"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "config", "set", "default_flavor=ignored", "server=ftp://example.com"); err == nil {
		t.Fatal("invalid URL accepted")
	}
	out, err := runCLI(t, "--json", "config", "get")
	if err != nil || !strings.Contains(out, "https://example.com") || !strings.Contains(out, "cpu-small") {
		t.Fatalf("config: %s, %v", out, err)
	}
	if _, err := runCLI(t, "config", "unset", "server", "default_flavor"); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "config", "get")
	if err != nil || !strings.Contains(out, "--") || strings.Contains(out, "cpu-small") {
		t.Fatalf("config: %s, %v", out, err)
	}
}
