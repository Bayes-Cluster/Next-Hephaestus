package config

import (
	"errors"
	"net/url"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
)

type ObjectStorage struct {
	Enabled          bool              `yaml:"enabled"`
	Endpoint         string            `yaml:"endpoint"`
	PublicEndpoint   string            `yaml:"public_endpoint"`
	Bucket           string            `yaml:"bucket"`
	Region           string            `yaml:"region"`
	AccessKey        string            `yaml:"access_key"`
	SecretKey        string            `yaml:"secret_key"`
	ForcePathStyle   *bool             `yaml:"force_path_style"`
	SyncImage        string            `yaml:"sync_image"`
	ServiceNamespace string            `yaml:"service_namespace"`
	ServicePodLabels map[string]string `yaml:"service_pod_labels"`
	ServicePort      int32             `yaml:"service_port"`
}

func (c *ObjectStorage) loadEnv() {
	for name, target := range map[string]*string{
		"HEPH_S3_ACCESS_KEY": &c.AccessKey, "HEPH_S3_SECRET_KEY": &c.SecretKey, "HEPH_S3_SYNC_IMAGE": &c.SyncImage,
	} {
		if value := os.Getenv(name); value != "" {
			*target = value
		}
	}
	if c.Region == "" {
		c.Region = "us-east-1"
	}
	if c.ForcePathStyle == nil {
		c.ForcePathStyle = ptr.To(true)
	}
}

func S3Endpoint(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery ||
		(u.Path != "" && u.Path != "/") || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("S3 endpoint must be an HTTP(S) origin")
	}
	return u, nil
}

func (c ObjectStorage) validate() error {
	if c.Enabled {
		if _, err := S3Endpoint(c.Endpoint); err != nil {
			return err
		}
		if _, err := S3Endpoint(c.PublicEndpoint); err != nil {
			return err
		}
		if len(c.Bucket) < 3 || len(c.Bucket) > 63 || !IsName(c.Bucket) || strings.TrimSpace(c.AccessKey) == "" || strings.TrimSpace(c.SecretKey) == "" {
			return errors.New("object_storage requires a bucket and S3 credentials")
		}
	}
	if c.ServiceNamespace != "" || len(c.ServicePodLabels) > 0 || c.ServicePort != 0 {
		if !c.Enabled || !IsLabel(c.ServiceNamespace) || len(c.ServicePodLabels) == 0 || c.ServicePort < 1 || c.ServicePort > 65535 {
			return errors.New("object_storage service egress requires a namespace, pod labels and TCP port")
		}
		for key, value := range c.ServicePodLabels {
			if len(validation.IsQualifiedName(key)) != 0 || len(validation.IsValidLabelValue(value)) != 0 {
				return errors.New("invalid object_storage service pod label")
			}
		}
	}
	return nil
}
