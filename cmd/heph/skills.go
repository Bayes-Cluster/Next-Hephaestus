package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Bayes-Cluster/Next-Hephaestus/skills"
	"github.com/spf13/cobra"
)

type skillResult struct {
	Agent  string `json:"agent"`
	Path   string `json:"path"`
	Action string `json:"action"`
}

var skillAgents = []struct{ name, parent, dir string }{
	{"claude-code", ".claude", ".claude/skills"},
	{"codex", ".codex", ".codex/skills"},
	{"gemini", ".gemini", ".gemini/config/skills"},
}

func skillsCommand() *cobra.Command {
	root := &cobra.Command{Use: "skills", Short: "Manage the Next-Hephaestus skill for coding agents"}
	for _, action := range []string{"install", "uninstall"} {
		var agents []string
		cmd := &cobra.Command{Use: action, Short: action + " the Next-Hephaestus skill", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				home, err := os.UserHomeDir()
				if err != nil {
					return err
				}
				results, err := manageSkills(home, agents, action == "install")
				if err != nil {
					return err
				}
				return printOutput(cmd, results)
			}}
		cmd.Flags().StringSliceVarP(&agents, "agent", "a", nil, "agent (claude-code, codex, gemini, or all), repeatable or comma-separated")
		root.AddCommand(cmd)
	}
	return root
}

func manageSkills(home string, names []string, install bool) ([]skillResult, error) {
	selected := map[string]bool{}
	for _, name := range names {
		switch name {
		case "claude-code", "codex", "gemini", "all":
			selected[name] = true
		default:
			return nil, fmt.Errorf("unknown agent %q (use claude-code, codex, gemini, or all)", name)
		}
	}
	var results []skillResult
	for _, agent := range skillAgents {
		if len(names) == 0 {
			info, err := os.Stat(filepath.Join(home, agent.parent))
			if errors.Is(err, os.ErrNotExist) || err == nil && !info.IsDir() {
				continue
			}
			if err != nil {
				return results, err
			}
		} else if !selected[agent.name] && !selected["all"] {
			continue
		}
		path := filepath.Join(home, agent.dir, "next-hephaestus", "SKILL.md")
		action, err := manageSkill(path, install)
		if err != nil {
			return results, fmt.Errorf("%s: %w", agent.name, err)
		}
		results = append(results, skillResult{agent.name, path, action})
	}
	if len(results) == 0 {
		return nil, errors.New("no coding agents detected; pass --agent claude-code, codex, gemini, or all")
	}
	return results, nil
}

func manageSkill(path string, install bool) (string, error) {
	info, err := os.Lstat(path)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return "", err
	}
	if missing && !install {
		return "skipped", nil
	}
	if !missing && !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a regular file", path)
	}
	if !install {
		return "removed", os.Remove(path)
	}
	action := "installed"
	if !missing {
		contents, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if string(contents) == skills.NextHephaestus {
			return "skipped", nil
		}
		action = "updated"
	}
	return action, writeLocalFile(path, []byte(skills.NextHephaestus))
}
