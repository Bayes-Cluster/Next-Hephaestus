package k8s

import (
	"encoding/json"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

const cloneConfigAnnotation = "next-hephaestus.io/clone-config"

func encodeCloneConfig(config api.WorkloadCloneConfig) string {
	data, _ := json.Marshal(config)
	return string(data)
}

func decodeCloneConfig(annotations map[string]string) *api.WorkloadCloneConfig {
	var config api.WorkloadCloneConfig
	if json.Unmarshal([]byte(annotations[cloneConfigAnnotation]), &config) != nil {
		return nil
	}
	return &config
}
