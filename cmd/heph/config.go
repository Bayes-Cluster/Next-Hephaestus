package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

type userConfig map[string]string

var userConfigKeys = []string{"server", "default_flavor", "default_image", "default_group"}

func configPath() (string, error) {
	path, err := auth.CredentialsPath()
	return filepath.Join(filepath.Dir(path), "config.yaml"), err
}

func normalizeServer(server string) (string, error) {
	server = strings.TrimSpace(server)
	if server != "" && !strings.Contains(server, "://") {
		server = "https://" + server
	}
	server = strings.TrimRight(server, "/")
	_, err := heph.NewClient(server, nil)
	return server, err
}

func loadUserConfig() (userConfig, error) {
	path, err := configPath()
	if err != nil {
		return nil, err
	}
	cfg := userConfig{}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s must contain one YAML document", path)
	}
	if cfg == nil {
		cfg = userConfig{}
	}
	for key, value := range cfg {
		if !slices.Contains(userConfigKeys, key) {
			return nil, fmt.Errorf("unknown config key %q in %s", key, path)
		}
		if key == "server" && value != "" {
			cfg[key], err = normalizeServer(value)
			if err != nil {
				return nil, fmt.Errorf("read server in %s: %w", path, err)
			}
		}
	}
	return cfg, nil
}

func (cfg userConfig) save() error {
	path, err := configPath()
	if err != nil {
		return err
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return writeLocalFile(path, raw)
}

func writeLocalFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".heph-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func configCommand() *cobra.Command {
	root := &cobra.Command{Use: "config", Short: "Manage local defaults"}
	root.AddCommand(&cobra.Command{Use: "get [KEY]", Short: "Show local defaults", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			keys := userConfigKeys
			if len(args) > 0 {
				if !slices.Contains(keys, args[0]) {
					return fmt.Errorf("unknown config key %q", args[0])
				}
				keys = args
			}
			cfg, err := loadUserConfig()
			if err != nil {
				return err
			}
			values := userConfig{}
			for _, key := range keys {
				values[key] = cfg[key]
			}
			return printOutput(cmd, values)
		}})
	for _, action := range []string{"set", "unset"} {
		use := "unset KEY [...]"
		if action == "set" {
			use = "set KEY=VALUE [...]"
		}
		root.AddCommand(&cobra.Command{Use: use, Short: action + " local defaults", Args: cobra.MinimumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				cfg, err := loadUserConfig()
				if err != nil {
					return err
				}
				for _, arg := range args {
					key, value, assignment := strings.Cut(arg, "=")
					if !slices.Contains(userConfigKeys, key) {
						return fmt.Errorf("unknown config key %q", key)
					}
					if action == "unset" {
						if assignment {
							return fmt.Errorf("unset expects a key, got %q", arg)
						}
						delete(cfg, key)
						continue
					}
					if !assignment || strings.TrimSpace(value) == "" {
						return fmt.Errorf("expected %s=VALUE with a non-empty value", key)
					}
					if key == "server" {
						value, err = normalizeServer(value)
						if err != nil {
							return err
						}
					}
					cfg[key] = value
				}
				if err := cfg.save(); err != nil {
					return err
				}
				return printOutput(cmd, cfg)
			}})
	}
	return root
}
