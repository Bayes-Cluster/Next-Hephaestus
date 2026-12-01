package client

import (
	"context"
	"fmt"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

type SubmitInput struct {
	api.WorkloadStorage
	WorkingDir       string            `json:"working_dir" jsonschema:"Local Git working directory"`
	Flavor           string            `json:"flavor"`
	Image            string            `json:"image"`
	Command          []string          `json:"command"`
	Kind             string            `json:"kind,omitempty" jsonschema:"Workload kind: job or jobset"`
	Replicas         *int32            `json:"replicas,omitempty" jsonschema:"Number of indexed JobSet pods (minimum 1, default 1)"`
	Datasets         []string          `json:"datasets,omitempty"`
	IncludeDirtyDiff bool              `json:"include_dirty_diff,omitempty"`
	Name             string            `json:"name,omitempty"`
	Env              map[string]string `json:"env,omitempty"`
}

func (s SubmitInput) Request(ctx context.Context) (api.SubmitJobRequest, error) {
	if s.WorkingDir == "" || len(s.Command) == 0 {
		return api.SubmitJobRequest{}, fmt.Errorf("working_dir and command are required")
	}
	git, err := GitContext(ctx, s.WorkingDir, s.IncludeDirtyDiff)
	if err != nil {
		return api.SubmitJobRequest{}, err
	}
	kind := s.Kind
	if kind == "" {
		kind = api.KindJob
	}
	req := api.SubmitJobRequest{Name: s.Name, Kind: kind, Flavor: s.Flavor, Image: s.Image, Command: s.Command, Env: s.Env, Datasets: s.Datasets, Git: git,
		WorkloadStorage: s.WorkloadStorage, Replicas: s.Replicas}
	return req, nil
}
