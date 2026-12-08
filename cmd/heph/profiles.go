package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

type launchProfile struct {
	Setup                 string            `yaml:"setup"`
	Run                   string            `yaml:"run"`
	ActiveDeadlineSeconds *int64            `yaml:"active_deadline_seconds"`
	BackoffLimit          *int32            `yaml:"backoff_limit"`
	Flavor                string            `yaml:"flavor"`
	Image                 string            `yaml:"image"`
	Group                 string            `yaml:"group"`
	Replicas              *int32            `yaml:"replicas"`
	Bindings              []profileBinding  `yaml:"bindings"`
	Datasets              []string          `yaml:"datasets"`
	Dirty                 *bool             `yaml:"dirty"`
	Mounts                []profileMount    `yaml:"mounts"`
	EnvSecrets            []string          `yaml:"env_secrets"`
	Env                   map[string]string `yaml:"env"`
	SHMSize               string            `yaml:"shm_size"`
	ScratchSize           string            `yaml:"scratch_size"`
	MountWorkspace        *bool             `yaml:"mount_workspace"`
	Ports                 []int             `yaml:"ports"`
	OnIdle                string            `yaml:"on_idle"`
	IdleTimeoutMinutes    int               `yaml:"idle_timeout_minutes"`
	MaxRuntimeMinutes     int               `yaml:"max_runtime_minutes"`
}

// profileBinding names the artifact or run a job mounts, as a binding string or a mapping.
type profileBinding struct {
	Type      string `yaml:"type"`
	Source    string `yaml:"source"`
	MountPath string `yaml:"mount_path"`
	Mode      string `yaml:"mode"`
}

func (b *profileBinding) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		binding, err := api.ParseBinding(node.Value)
		*b = profileBinding(binding)
		return err
	}
	type fields profileBinding
	if node.Kind != yaml.MappingNode {
		return errors.New("profile binding must be a binding string or mapping")
	}
	for i := 0; i < len(node.Content); i += 2 {
		switch key := node.Content[i].Value; key {
		case "type", "source", "mount_path", "mode":
		default:
			return fmt.Errorf("unknown profile binding field %q", key)
		}
	}
	if err := node.Decode((*fields)(b)); err != nil {
		return err
	}
	if b.Type == "" {
		b.Type = "artifact"
	}
	return nil
}

func (p launchProfile) runCommand(args []string) ([]string, error) {
	if len(args) != 0 {
		return args, nil
	}
	if strings.TrimSpace(p.Run) == "" {
		return nil, errors.New("specify a command after -- or set run in the launch profile")
	}
	return []string{"/bin/sh", "-c", p.Run}, nil
}

// resolveGroup returns the group a command acts under. --group wins, then the fallback (the group
// of a launch profile), then default_group from heph config. Empty leaves the choice to the
// server, which uses the default group selected there.
func resolveGroup(cmd *cobra.Command, fallback string) (string, error) {
	flags := cmd.Flags()
	if flags.Changed("group") {
		return flags.Lookup("group").Value.String(), nil
	}
	if fallback != "" {
		return fallback, nil
	}
	cfg, err := loadUserConfig()
	if err != nil {
		return "", err
	}
	return cfg["default_group"], nil
}

func applyUserDefaults(cmd *cobra.Command, flavor, image *string) error {
	useFlavor := *flavor == "" && !cmd.Flags().Changed("flavor")
	useImage := *image == "" && !cmd.Flags().Changed("image")
	if !useFlavor && !useImage {
		return nil
	}
	cfg, err := loadUserConfig()
	if err != nil {
		return err
	}
	if useFlavor {
		*flavor = cfg["default_flavor"]
	}
	if useImage {
		*image = cfg["default_image"]
	}
	return nil
}

type profileMount struct {
	Type      string `yaml:"type"`
	Name      string `yaml:"name"`
	MountPath string `yaml:"mount_path"`
	ReadOnly  bool   `yaml:"read_only"`
}

func (m *profileMount) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		mount, err := api.ParseMount(node.Value)
		*m = profileMount(mount)
		return err
	}
	type fields profileMount
	if node.Kind != yaml.MappingNode {
		return errors.New("profile mount must be a mount string or mapping")
	}
	for i := 0; i < len(node.Content); i += 2 {
		switch key := node.Content[i].Value; key {
		case "type", "name", "mount_path", "read_only":
		default:
			return fmt.Errorf("unknown profile mount field %q", key)
		}
	}
	return node.Decode((*fields)(m))
}

func profileFlags(cmd *cobra.Command) func() (launchProfile, error) {
	flags := cmd.Flags()
	name := flags.String("profile", "", "launch profile name")
	filename := flags.String("profile-file", "heph.yaml", "launch profile YAML file")
	return func() (launchProfile, error) {
		if *name == "" {
			if flags.Changed("profile") || flags.Changed("profile-file") {
				return launchProfile{}, errors.New("specify a non-empty --profile name")
			}
			return launchProfile{}, nil
		}
		return loadProfile(*filename, *name)
	}
}

func loadProfile(filename, name string) (launchProfile, error) {
	file, err := os.Open(filename)
	if err != nil {
		return launchProfile{}, err
	}
	defer file.Close()
	var doc struct {
		Profiles map[string]launchProfile `yaml:"profiles"`
	}
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil {
		return launchProfile{}, fmt.Errorf("read launch profiles from %s: %w", filename, err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return launchProfile{}, fmt.Errorf("%s must contain one YAML document", filename)
	}
	profile, ok := doc.Profiles[name]
	if !ok {
		return launchProfile{}, fmt.Errorf("profile %q not found in %s", name, filename)
	}
	return profile, nil
}

func (p launchProfile) apply(cmd *cobra.Command, flavor, image, group *string, env *map[string]string, opts *api.WorkloadStorage) {
	flags := cmd.Flags()
	if !flags.Changed("flavor") {
		*flavor = p.Flavor
	}
	if !flags.Changed("image") {
		*image = p.Image
	}
	if !flags.Changed("group") {
		*group = p.Group
	}
	if len(p.Env) > 0 {
		merged := maps.Clone(p.Env)
		maps.Copy(merged, *env)
		*env = merged
	}
	opts.SHMSize = p.SHMSize
	opts.ScratchSize = p.ScratchSize
	opts.MountWorkspace = p.MountWorkspace
	if !flags.Changed("mount") {
		for _, mount := range p.Mounts {
			opts.Mounts = append(opts.Mounts, api.MountSpec(mount))
		}
	}
	if !flags.Changed("bind") {
		for _, binding := range p.Bindings {
			opts.Bindings = append(opts.Bindings, api.DataBinding(binding))
		}
	}
	if !flags.Changed("env-secret") {
		opts.EnvSecrets = p.EnvSecrets
	}
}
