package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

func (c *Config) integrationEnv() {
	for key, dst := range map[string]*string{
		"HEPH_GITEA_ADMIN_TOKEN":  &c.Directory.Gitea.AdminToken,
		"HEPH_OIDC_CLIENT_SECRET": &c.Auth.ClientSecret,
		"HEPH_WEB_SIGNING_KEY":    &c.Web.SigningKey,
		"HEPH_STORAGE_DSN":        &c.Storage.DSN,
	} {
		if value, ok := os.LookupEnv(key); ok {
			*dst = value
		}
	}
}

func (c *Config) validateIntegrations() error {
	if (c.Storage.Driver != "" || c.Storage.DSN != "") &&
		((c.Storage.Driver != "sqlite" && c.Storage.Driver != "postgres") || strings.TrimSpace(c.Storage.DSN) == "") {
		return errors.New("storage requires a supported driver and DSN")
	}
	b := c.Billing
	r := b.RateCard
	if (b.Mode != "" && b.Mode != "showback" && b.Mode != "prepaid") || b.GracePeriodMinutes < 0 || b.GracePeriodMinutes > 525600 ||
		b.CardMemoryMiB < 0 || r.CPUCoreHourMicros < 0 || r.MemoryGiBHourMicros < 0 ||
		r.GPUHourMicros < 0 || r.StorageGiBDayMicros < 0 {
		return errors.New("invalid billing mode, grace period, card memory or rates")
	}
	for _, value := range []string{c.Web.PublicURL, c.Directory.Gitea.URL, c.Web.HAMiSchedulerMetricsURL, c.Web.HAMiDeviceMetricsURL} {
		if value == "" {
			continue
		}
		u, err := url.Parse(value)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
			return errors.New("invalid service HTTP URL")
		}
	}
	if c.Directory.Gitea.PublicURL != "" {
		if _, err := ParseGitOrigin(c.Directory.Gitea.PublicURL); err != nil {
			return fmt.Errorf("directory.gitea.public_url: %w", err)
		}
	}
	if c.Web.PublicURL != "" {
		u, _ := url.Parse(c.Web.PublicURL)
		if (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
			return errors.New("web.public_url must be an origin")
		}
	}
	if c.Directory.Gitea.AdminToken != "" && c.Directory.Gitea.URL == "" {
		return errors.New("directory.gitea.url is required with an admin token")
	}
	if d := strings.TrimPrefix(c.Web.ProxyWildcardDomain, "*."); d != "" {
		if !IsName(d) || !strings.Contains(d, ".") || net.ParseIP(d) != nil || c.Web.PublicURL == "" {
			return errors.New("web.proxy_wildcard_domain requires a DNS domain and web.public_url")
		}
		u, _ := url.Parse(c.Web.PublicURL)
		host := strings.ToLower(u.Hostname())
		if host == d || strings.HasSuffix(host, "."+d) {
			return errors.New("wildcard proxy requires a control-plane origin outside the app cookie domain")
		}
	}
	if c.Storage.Driver == "postgres" && c.Web.SigningKey == "" {
		return errors.New("web.signing_key (or HEPH_WEB_SIGNING_KEY) is required with postgres storage")
	}
	if c.Web.SigningKey != "" && len(c.Web.SigningKey) < 32 {
		return errors.New("web.signing_key must contain at least 32 bytes")
	}
	if len(c.Web.PreviousSigningKeys) > 3 || (len(c.Web.PreviousSigningKeys) > 0 && c.Web.SigningKey == "") {
		return errors.New("web.previous_signing_keys requires an active signing key and supports at most three keys")
	}
	for _, key := range c.Web.PreviousSigningKeys {
		if len(key) < 32 {
			return errors.New("web.previous_signing_keys entries must contain at least 32 bytes")
		}
	}
	return nil
}
