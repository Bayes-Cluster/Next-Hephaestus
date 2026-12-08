package k8s

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
)

const (
	secretPrefix  = "heph-sec-"
	secretManager = "hephaestus.dev/managed-by"
	userSecret    = "user-secret"
	secretUpdated = "hephaestus.dev/updated-at"
)

func (m *Storage) vaultSecret(ctx context.Context, ns, name string) (*core.Secret, error) {
	if !config.IsLabel(name) {
		return nil, invalid("invalid secret name")
	}
	item, err := m.client.CoreV1().Secrets(ns).Get(ctx, secretPrefix+name, meta.GetOptions{})
	if apie.IsNotFound(err) || (err == nil && (item.Labels[secretManager] != userSecret || item.DeletionTimestamp != nil)) {
		return nil, api.Error{Code: "NOT_FOUND", Message: "user secret unavailable"}
	}
	return item, err
}

func secretInfo(s *core.Secret) api.SecretInfo {
	out := api.SecretInfo{Name: strings.TrimPrefix(s.Name, secretPrefix), Keys: []string{}, CreatedAt: s.CreationTimestamp.Time}
	for key := range s.Data {
		out.Keys = append(out.Keys, key)
	}
	slices.Sort(out.Keys)
	out.UpdatedAt, _ = time.Parse(time.RFC3339Nano, s.Annotations[secretUpdated])
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = out.CreatedAt
	}
	return out
}

func (m *Storage) ListSecrets(ctx context.Context, ns string) ([]api.SecretInfo, error) {
	list, err := m.client.CoreV1().Secrets(ns).List(ctx, meta.ListOptions{LabelSelector: secretManager + "=" + userSecret})
	if err != nil {
		return nil, err
	}
	out := []api.SecretInfo{}
	for _, item := range list.Items {
		if strings.HasPrefix(item.Name, secretPrefix) && item.Labels[secretManager] == userSecret {
			out = append(out, secretInfo(&item))
		}
	}
	slices.SortFunc(out, func(a, b api.SecretInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (m *Storage) SetSecret(ctx context.Context, ns, name string, values map[string]string) (out api.SecretInfo, err error) {
	if !config.IsLabel(name) || len(values) == 0 {
		return out, invalid("secret name and at least one key are required")
	}
	data := make(map[string][]byte, len(values))
	for key, value := range values {
		if len(validation.IsEnvVarName(key)) != 0 || strings.ContainsRune(value, 0) {
			return out, invalid("invalid secret key or value")
		}
		data[key] = []byte(value)
	}
	client := m.client.CoreV1().Secrets(ns)
	err = retry.OnError(retry.DefaultRetry, func(err error) bool { return apie.IsAlreadyExists(err) || apie.IsConflict(err) }, func() error {
		item, err := client.Get(ctx, secretPrefix+name, meta.GetOptions{})
		create := apie.IsNotFound(err)
		switch {
		case create:
			item = &core.Secret{ObjectMeta: meta.ObjectMeta{Name: secretPrefix + name, Namespace: ns, Labels: map[string]string{secretManager: userSecret}}, Type: core.SecretTypeOpaque}
		case err != nil:
			return err
		case item.Labels[secretManager] != userSecret || item.DeletionTimestamp != nil:
			return invalid("secret name is reserved")
		}
		if item.Annotations == nil {
			item.Annotations = map[string]string{}
		}
		item.Annotations[secretUpdated] = time.Now().UTC().Format(time.RFC3339Nano)
		item.Data = data
		if create {
			item, err = client.Create(ctx, item, meta.CreateOptions{})
		} else {
			item, err = client.Update(ctx, item, meta.UpdateOptions{})
		}
		if err == nil {
			out = secretInfo(item)
		}
		return err
	})
	return
}

// PatchSecret merges single keys into a user secret and removes others, leaving the keys the
// request does not name alone. A patch that would leave no key is refused: a secret with no
// keys could never be recreated under the same name.
func (m *Storage) PatchSecret(ctx context.Context, ns, name string, set map[string]string, remove []string) (out api.SecretInfo, err error) {
	if !config.IsLabel(name) {
		return out, invalid("invalid secret name")
	}
	data := make(map[string][]byte, len(set))
	for key, value := range set {
		if len(validation.IsEnvVarName(key)) != 0 || strings.ContainsRune(value, 0) {
			return out, invalid("invalid secret key or value")
		}
		data[key] = []byte(value)
	}
	client := m.client.CoreV1().Secrets(ns)
	err = retry.OnError(retry.DefaultRetry, apie.IsConflict, func() error {
		item, err := client.Get(ctx, secretPrefix+name, meta.GetOptions{})
		if err != nil {
			return err
		}
		if item.Labels[secretManager] != userSecret || item.DeletionTimestamp != nil {
			return invalid("secret name is reserved")
		}
		merged := make(map[string][]byte, len(item.Data)+len(set))
		for key, value := range item.Data {
			merged[key] = value
		}
		for key, value := range data {
			merged[key] = value
		}
		for _, key := range remove {
			delete(merged, key)
		}
		if len(merged) == 0 {
			return invalid("a secret keeps at least one key")
		}
		if item.Annotations == nil {
			item.Annotations = map[string]string{}
		}
		item.Annotations[secretUpdated] = time.Now().UTC().Format(time.RFC3339Nano)
		item.Data = merged
		item, err = client.Update(ctx, item, meta.UpdateOptions{})
		if err == nil {
			out = secretInfo(item)
		}
		return err
	})
	return
}

func (m *Storage) DeleteSecret(ctx context.Context, ns, name string) error {
	item, err := m.vaultSecret(ctx, ns, name)
	if err != nil {
		return err
	}
	return m.client.CoreV1().Secrets(ns).Delete(ctx, item.Name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &item.UID, ResourceVersion: &item.ResourceVersion}})
}

func (m *Storage) ValidateSourceSecret(ctx context.Context, ns, name string) error {
	s, err := m.vaultSecret(ctx, ns, name)
	if err != nil {
		return err
	}
	if len(s.Data["ACCESS_KEY_ID"]) == 0 || len(s.Data["SECRET_ACCESS_KEY"]) == 0 {
		return invalid("external S3 secret requires ACCESS_KEY_ID and SECRET_ACCESS_KEY")
	}
	return nil
}

// ValidateGitCredentialSecret checks that a vault secret can serve as a Git credential: nonempty
// `username` and `token` keys. The plaintext never leaves the vault.
func (m *Storage) ValidateGitCredentialSecret(ctx context.Context, ns, name string) error {
	s, err := m.vaultSecret(ctx, ns, name)
	if err != nil {
		return err
	}
	if len(s.Data["username"]) == 0 || len(s.Data["token"]) == 0 {
		return invalid("Git credential secret requires nonempty username and token keys")
	}
	return nil
}

// SecretKeys lists a vault secret's key names without their values.
func (m *Storage) SecretKeys(ctx context.Context, ns, name string) ([]string, error) {
	s, err := m.vaultSecret(ctx, ns, name)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(s.Data))
	for key := range s.Data {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys, nil
}
