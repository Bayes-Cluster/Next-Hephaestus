package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// ParseGitOrigin parses an HTTP(S) origin used for the managed Git service.
func ParseGitOrigin(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.Contains(value, "#") || u.RawQuery != "" || u.ForceQuery ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("must be an HTTP(S) origin")
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) == nil && len(validation.IsDNS1123Subdomain(host)) != 0 {
		return nil, errors.New("invalid HTTP(S) hostname")
	}
	if port := u.Port(); port != "" || strings.HasSuffix(u.Host, ":") {
		if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 {
			return nil, errors.New("invalid HTTP(S) port")
		}
	}
	return u, nil
}

func (g Git) validateManagedService() error {
	if g.InternalCloneURL != "" {
		if _, err := ParseGitOrigin(g.InternalCloneURL); err != nil {
			return fmt.Errorf("git.internal_clone_url: %w", err)
		}
	}
	if g.ServiceNamespace == "" && len(g.ServicePodLabels) == 0 && g.ServicePort == 0 {
		return nil
	}
	if !IsLabel(g.ServiceNamespace) || len(g.ServicePodLabels) == 0 || g.ServicePort < 1 || g.ServicePort > 65535 {
		return errors.New("Git service egress requires a namespace, pod labels and TCP port")
	}
	for key, value := range g.ServicePodLabels {
		if len(validation.IsQualifiedName(key)) != 0 || len(validation.IsValidLabelValue(value)) != 0 {
			return errors.New("invalid Git service pod label")
		}
	}
	return nil
}
