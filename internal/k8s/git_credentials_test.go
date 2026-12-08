package k8s

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

const testCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" // matches the commitSHA gate

// gitCredentialFixture loads the example config with one external allowed host, seeds a tenant
// whose namespace is u-alice, and returns a manager over the fakes.
func gitCredentialFixture(t *testing.T) (*Services, *store.Store, *config.Config) {
	t.Helper()
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Git.AllowedHosts = []string{"git.example.com", "gitea.example.com"}
	cfg.Git.CredentialHosts = []string{"git.example.com"}
	dsn := filepath.Join(t.TempDir(), "git.db")
	db := reopenStore(t, dsn)
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.Exec("INSERT INTO tenants (id,issuer,username,email,namespace,auth_source,status,role,created_at) VALUES ('alice','issuer','alice','','u-alice','local','active','member',1)"); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{JobSets: "JobSetList"})
	m := New(fake.NewSimpleClientset(), dyn, cfg)
	m.Jobs.dataStore, m.DevPods.dataStore = db, db
	return m, db, cfg
}

func jobSetPodOf(t *testing.T, m *Services, ns, name string) core.PodSpec {
	t.Helper()
	set, err := m.Jobs.dynamic.Resource(JobSets).Namespace(ns).Get(t.Context(), name, meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	replicated, _, err := unstructured.NestedSlice(set.Object, "spec", "replicatedJobs")
	if err != nil || len(replicated) == 0 {
		t.Fatalf("replicatedJobs of %s: %v", name, err)
	}
	template, _, err := unstructured.NestedMap(replicated[0].(map[string]any), "template")
	if err != nil {
		t.Fatal(err)
	}
	var jobTemplate batch.JobTemplateSpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(template, &jobTemplate); err != nil {
		t.Fatal(err)
	}
	return jobTemplate.Spec.Template.Spec
}

func TestVaultBindingCloneMountsUserSecret(t *testing.T) {
	ctx := t.Context()
	m, db, _ := gitCredentialFixture(t)
	const ns, host, secret = "u-alice", "git.example.com", "github"
	if _, err := db.AddGitCredential(ctx, "alice", api.GitCredentialBinding{Host: host, SecretName: secret}); err != nil {
		t.Fatal(err)
	}
	if err := db.SeedCatalog(ctx, m.Jobs.cfg); err != nil {
		t.Fatal(err)
	}
	request := func(name string) api.SubmitJobRequest {
		return api.SubmitJobRequest{Name: name, Flavor: "cpu-small", Image: "pytorch-cpu", Command: []string{"true"},
			Git: api.GitContext{RepoURL: "https://" + host + "/alice/repo.git", CommitSHA: testCommit}}
	}
	// Without client headers, the binding mounts the vault Secret with a keys-only projection.
	if _, err := m.Jobs.SubmitJob(groupContext(ctx), ns, request("bound"), ""); err != nil {
		t.Fatal(err)
	}
	pod := jobSetPodOf(t, m, ns, "bound")
	mounted, volume := gitAuthMount(pod)
	if !mounted || !volume {
		t.Fatal("the bound clone lost its git-auth mount")
	}
	auth := podVolume(pod, "git-auth")
	if auth.Secret.SecretName != "heph-sec-"+secret || ptr.Deref(auth.Secret.Optional, false) || len(auth.Secret.Items) != 2 {
		t.Fatalf("vault mount = %+v, want the projected user secret, mandatory", auth.Secret)
	}
	for _, item := range auth.Secret.Items {
		if item.Path != item.Key || (item.Key != "username" && item.Key != "token") {
			t.Fatalf("projection item = %+v, want username and token only", item)
		}
	}
	if mainMounts(pod, "git-auth") {
		t.Fatal("the main container mounts Git credentials")
	}
	secrets, err := m.Jobs.client.CoreV1().Secrets(ns).List(ctx, meta.ListOptions{})
	if err != nil || len(secrets.Items) != 0 {
		t.Fatalf("vault-bound submission minted Secret copies: %d, %v", len(secrets.Items), err)
	}
	// Client headers win: the copy Secret replaces the vault mount.
	if _, err := m.Jobs.SubmitJob(groupContext(ctx), ns, request("headers"), "header-token", "cnb"); err != nil {
		t.Fatal(err)
	}
	pod = jobSetPodOf(t, m, ns, "headers")
	auth = podVolume(pod, "git-auth")
	if !strings.HasPrefix(auth.Secret.SecretName, "heph-git-") || auth.Secret.Items != nil || ptr.Deref(auth.Secret.Optional, false) {
		t.Fatalf("header mount = %+v, want the heph-git-* copy Secret as before", auth.Secret)
	}
	created, err := m.Jobs.client.CoreV1().Secrets(ns).Get(ctx, auth.Secret.SecretName, meta.GetOptions{})
	if err != nil || string(created.Data["token"]) != "header-token" || string(created.Data["username"]) != "cnb" {
		t.Fatalf("header copy Secret = %v", err)
	}
	// No binding and no headers: no credential at all, as before.
	if _, err := db.DeleteGitCredential(ctx, "alice", host); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Jobs.SubmitJob(groupContext(ctx), ns, request("unbound"), ""); err != nil {
		t.Fatal(err)
	}
	pod = jobSetPodOf(t, m, ns, "unbound")
	if _, volume := gitAuthMount(pod); volume {
		t.Fatal("an unbound host mounted a credential")
	}
}

func TestDevPodGitClone(t *testing.T) {
	ctx := t.Context()
	m, db, _ := gitCredentialFixture(t)
	const ns, host, secret = "u-alice", "git.example.com", "github"
	if _, err := db.AddGitCredential(ctx, "alice", api.GitCredentialBinding{Host: host, SecretName: secret}); err != nil {
		t.Fatal(err)
	}
	if err := db.SeedCatalog(ctx, m.Jobs.cfg); err != nil {
		t.Fatal(err)
	}
	req := api.CreateDevPodRequest{Name: "studio", Flavor: "cpu-small", Image: "pytorch-cpu",
		Git: &api.GitContext{RepoURL: "https://" + host + "/alice/repo.git", CommitSHA: testCommit}}
	created, err := m.DevPods.CreateDevPod(groupContext(ctx), ns, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if created.GitPath != "/workspace/devpods/studio" {
		t.Fatalf("git_path = %q", created.GitPath)
	}
	d, err := m.Jobs.client.AppsV1().Deployments(ns).Get(ctx, "studio", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	spec := d.Spec.Template.Spec
	if len(spec.InitContainers) != 1 {
		t.Fatalf("init containers = %d", len(spec.InitContainers))
	}
	init := spec.InitContainers[0]
	if init.Command[6] != "/workspace/devpods/studio" {
		t.Fatalf("clone target = %q", init.Command[6])
	}
	var workspaceMounted, authMounted bool
	for _, mount := range init.VolumeMounts {
		if mount.Name == "workspace" && mount.MountPath == "/workspace" {
			workspaceMounted = true
		}
		if mount.Name == "git-auth" {
			authMounted = mount.ReadOnly && mount.MountPath == "/git-auth"
		}
	}
	if !workspaceMounted || !authMounted {
		t.Fatalf("clone mounts: workspace=%v auth=%v", workspaceMounted, authMounted)
	}
	auth := podVolume(spec, "git-auth")
	if auth.Secret.SecretName != "heph-sec-"+secret || !ptr.Deref(auth.Secret.Optional, false) || len(auth.Secret.Items) != 2 {
		t.Fatalf("DevPod vault mount = %+v, want the projected user secret, optional", auth.Secret)
	}
	if mainMounts(spec, "git-auth") || mainMounts(spec, "source") {
		t.Fatal("the DevPod main container mounts clone plumbing")
	}
	for _, mount := range spec.Containers[0].VolumeMounts {
		if mount.Name == "workspace" && mount.MountPath == "/workspace" {
			return
		}
	}
	t.Fatal("the DevPod main container lost its workspace")
}

// TestCloneScriptIdentity pins the reuse contract of the clone script: an existing checkout is
// kept when its origin matches and the requested commit is HEAD or an ancestor of it (a DevPod
// user's own commits survive); an origin mismatch, an unrelated or missing HEAD, or a rebuilt
// DevPod name sweeps the tree and clones fresh. The sweep never removes the target itself —
// on Jobs it is the mount point. A git stub stands in for the binary so the decision, not the
// network, is under test.
func TestCloneScriptIdentity(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(stub, 0o700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
while [ "$1" = "-c" ]; do shift 2; done
case "$1" in
  -C)
    dir="$2"; sub="$3"; shift 3
    case "$sub" in
      config) cat "$dir/.stub-url" 2>/dev/null ;;
      merge-base)
        head=$(cat "$dir/.stub-head" 2>/dev/null)
        commit="$2"
        if [ -n "$head" ] && [ "$commit" = "$head" ]; then exit 0; fi
        if [ -n "$head" ] && [ -f "$dir/.stub-ancestors" ] && grep -qx "$commit" "$dir/.stub-ancestors"; then exit 0; fi
        exit 1 ;;
      checkout) : ;;
      *) exit 1 ;;
    esac ;;
  clone)
    url=""; target=""
    for arg in "$@"; do
      case "$arg" in clone|--no-checkout|--|-c|*Redirects*|*protocol.*) continue ;; esac
      if [ -z "$url" ]; then url="$arg"; else target="$arg"; fi
    done
    printf '%s' "$url" > "$target/.stub-url"
    printf '%s' "$CLONE_COMMIT" > "$target/.stub-head"
    rm -f "$target/.stub-ancestors"
    echo cloned ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(stub, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(url, commit, target string) string {
		t.Helper()
		// Pin the inode, not the path: a sweep that removes and recreates the target root
		// passes an IsDir check but is exactly the regression that breaks Jobs, where the
		// target is the mount point. SameFile survives a contents-only sweep and fails on
		// rm-then-mkdir. An absent target (mkdir branch) has no inode to preserve.
		before, beforeErr := os.Stat(target)
		if beforeErr != nil && !os.IsNotExist(beforeErr) {
			t.Fatalf("target root stat failed before the run: %v", beforeErr)
		}
		cmd := exec.Command("sh", "-c", cloneScript, "git-clone", url, commit, target)
		cmd.Env = append(os.Environ(), "PATH="+stub+":"+os.Getenv("PATH"), "CLONE_COMMIT="+commit)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("clone script failed: %v: %s", err, out)
		}
		after, statErr := os.Stat(target)
		if statErr != nil || !after.IsDir() {
			t.Fatalf("clone target root missing after run: %v", statErr)
		}
		if beforeErr == nil && !os.SameFile(before, after) {
			t.Fatalf("the sweep replaced the target root instead of clearing its contents")
		}
		return string(out)
	}
	seed := func(target, head, url string, ancestors ...string) {
		t.Helper()
		if err := os.MkdirAll(target, 0o700); err != nil {
			t.Fatal(err)
		}
		// An empty head means no resolvable HEAD at all: the leftover from the previous
		// case must go, not merely stay unwritten.
		if head == "" {
			if err := os.Remove(filepath.Join(target, ".stub-head")); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(filepath.Join(target, ".stub-head"), []byte(head), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, ".stub-url"), []byte(url), 0o600); err != nil {
			t.Fatal(err)
		}
		if len(ancestors) > 0 {
			if err := os.WriteFile(filepath.Join(target, ".stub-ancestors"), []byte(strings.Join(ancestors, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.Remove(filepath.Join(target, ".stub-ancestors")); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(target, "marker"), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		// A hidden directory stands in for untracked dotfiles a contents-only sweep must
		// clear as well; rm -rf "$target"/* would miss it.
		if err := os.MkdirAll(filepath.Join(target, ".stale"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, ".stale", "keep"), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state := func(target string) (head, url string) {
		data, _ := os.ReadFile(filepath.Join(target, ".stub-head"))
		head = strings.TrimSpace(string(data))
		data, _ = os.ReadFile(filepath.Join(target, ".stub-url"))
		url = strings.TrimSpace(string(data))
		return head, url
	}
	// reused asserts both seeded leftovers independently survived; swept asserts each one
	// independently gone. The split matters: a combined both-present check short-circuits
	// false once a sweep removes the visible marker, so a surviving hidden sentinel would
	// never fail it — exactly what a `rm -rf "$target"/*` mutation exploits.
	reused := func(target, what string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(target, "marker")); err != nil {
			t.Fatalf("%s swept the visible marker", what)
		}
		if _, err := os.Stat(filepath.Join(target, ".stale", "keep")); err != nil {
			t.Fatalf("%s swept the hidden sentinel", what)
		}
	}
	swept := func(target, what string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(target, "marker")); err == nil {
			t.Fatalf("%s kept the visible marker", what)
		}
		if _, err := os.Stat(filepath.Join(target, ".stale", "keep")); err == nil {
			t.Fatalf("%s kept the hidden sentinel", what)
		}
	}

	const repoA, repoB = "https://git.example.com/a/repo.git", "https://git.example.com/b/repo.git"
	// The internal resolved URL of a managed origin: remote.origin.url stores it, so restart
	// equivalence is checked resolved-URL against resolved-URL.
	const internal = "http://gitea.hephaestus-system.svc.cluster.local:3000/alice/repo.git"
	target := filepath.Join(t.TempDir(), "devpods", "studio")

	// An equal HEAD under the same origin is reused: the seeded leftovers survive the run.
	seed(target, "aaaaaaaa", repoA)
	if out := run(repoA, "aaaaaaaa", target); !strings.Contains(out, "reusable") {
		t.Fatalf("matching checkout ran the clone: %s", out)
	}
	reused(target, "a matching checkout")
	// A requested commit that is an ancestor of HEAD is reused too: the DevPod user's own
	// commits survive stop/start and resize.
	seed(target, "aaaaaaaa", repoA, "0000early")
	if out := run(repoA, "0000early", target); !strings.Contains(out, "reusable") {
		t.Fatalf("ancestor commit ran the clone: %s", out)
	}
	reused(target, "an ancestor-requested checkout")
	// Internal-URL identity across restarts: gitCloneInput rewrites a managed origin to its
	// internal clone URL before rendering, so a restart compares internal against internal
	// and must reuse.
	seed(target, "aaaaaaaa", internal)
	if out := run(internal, "aaaaaaaa", target); !strings.Contains(out, "reusable") {
		t.Fatalf("resolved managed origin ran the clone: %s", out)
	}
	reused(target, "a managed-origin checkout")
	// A different commit that is unrelated to HEAD re-clones: the seeded tree is swept,
	// hidden entries included.
	seed(target, "aaaaaaaa", repoA)
	if out := run(repoA, "bbbbbbbb", target); !strings.Contains(out, "cloned") {
		t.Fatalf("unrelated commit skipped the clone: %s", out)
	}
	swept(target, "an unrelated HEAD")
	if head, url := state(target); head != "bbbbbbbb" || url != repoA {
		t.Fatalf("stale commit kept: head=%q url=%q", head, url)
	}
	// A different origin under the same rebuilt name re-clones too.
	seed(target, "bbbbbbbb", repoA)
	run(repoB, "bbbbbbbb", target)
	swept(target, "a foreign checkout")
	if head, url := state(target); head != "bbbbbbbb" || url != repoB {
		t.Fatalf("stale origin kept: head=%q url=%q", head, url)
	}
	// A missing HEAD — an interrupted clone — sweeps instead of skipping.
	seed(target, "", repoB)
	if out := run(repoB, "bbbbbbbb", target); !strings.Contains(out, "cloned") {
		t.Fatalf("an interrupted clone skipped the clone: %s", out)
	}
	swept(target, "an interrupted clone")
	// An absent target takes the mkdir branch and lands a fresh checkout.
	fresh := filepath.Join(t.TempDir(), "devpods", "brand-new")
	if out := run(repoB, "bbbbbbbb", fresh); !strings.Contains(out, "cloned") {
		t.Fatalf("an absent target skipped the clone: %s", out)
	}
	if head, url := state(fresh); head != "bbbbbbbb" || url != repoB {
		t.Fatalf("fresh target = head=%q url=%q", head, url)
	}
}

func TestDevPodGitValidation(t *testing.T) {
	m, _, _ := gitCredentialFixture(t)
	ctx := groupContext(t.Context())
	cases := []struct {
		name string
		req  api.CreateDevPodRequest
	}{
		{"patch refused", api.CreateDevPodRequest{Name: "a", Flavor: "cpu-small", Image: "pytorch-cpu",
			Git: &api.GitContext{RepoURL: "https://git.example.com/a/b.git", CommitSHA: testCommit, Patch: "x"}}},
		{"commit without repo", api.CreateDevPodRequest{Name: "b", Flavor: "cpu-small", Image: "pytorch-cpu",
			Git: &api.GitContext{CommitSHA: testCommit}}},
		{"workspace mount required", api.CreateDevPodRequest{Name: "c", Flavor: "cpu-small", Image: "pytorch-cpu",
			WorkloadStorage: api.WorkloadStorage{MountWorkspace: ptr.To(false)},
			Git:             &api.GitContext{RepoURL: "https://git.example.com/a/b.git", CommitSHA: testCommit}}},
		{"host outside allowed_hosts", api.CreateDevPodRequest{Name: "d", Flavor: "cpu-small", Image: "pytorch-cpu",
			Git: &api.GitContext{RepoURL: "https://github.com/a/b.git", CommitSHA: testCommit}}},
	}
	for _, tc := range cases {
		if _, err := m.DevPods.CreateDevPod(ctx, "u-alice", tc.req, ""); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
}

func TestBoundSecretRefusedAsEnvSecret(t *testing.T) {
	ctx := t.Context()
	m, db, _ := gitCredentialFixture(t)
	if err := db.SeedCatalog(ctx, m.Jobs.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddGitCredential(ctx, "alice", api.GitCredentialBinding{Host: "git.example.com", SecretName: "github"}); err != nil {
		t.Fatal(err)
	}
	secret := &core.Secret{ObjectMeta: meta.ObjectMeta{Name: "heph-sec-github", Namespace: "u-alice",
		Labels: map[string]string{secretManager: userSecret}},
		Data: map[string][]byte{"username": []byte("cnb"), "token": []byte("t")}}
	if _, err := m.Jobs.client.CoreV1().Secrets("u-alice").Create(ctx, secret, meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	req := api.SubmitJobRequest{Name: "leaky", Flavor: "cpu-small", Image: "pytorch-cpu", Command: []string{"true"},
		Git:             api.GitContext{RepoURL: "https://git.example.com/alice/repo.git", CommitSHA: testCommit},
		WorkloadStorage: api.WorkloadStorage{EnvSecrets: []string{"github"}}}
	if _, err := m.Jobs.SubmitJob(groupContext(ctx), "u-alice", req, ""); err == nil {
		t.Fatal("a bound secret became environment")
	} else if apiErr, ok := err.(api.Error); !ok || apiErr.Code != "CONFLICT" {
		t.Fatalf("bound secret as env = %v, want CONFLICT", err)
	}
}

func gitAuthMount(pod core.PodSpec) (initMounted, volumeSet bool) {
	if len(pod.InitContainers) > 0 {
		for _, mount := range pod.InitContainers[0].VolumeMounts {
			if mount.Name == "git-auth" {
				initMounted = mount.ReadOnly && mount.MountPath == "/git-auth"
			}
		}
	}
	volumeSet = podVolume(pod, "git-auth").Secret != nil
	return initMounted, volumeSet
}

func podVolume(pod core.PodSpec, name string) core.Volume {
	for _, volume := range pod.Volumes {
		if volume.Name == name {
			return volume
		}
	}
	return core.Volume{}
}

func mainMounts(pod core.PodSpec, name string) bool {
	if len(pod.Containers) == 0 {
		return false
	}
	for _, mount := range pod.Containers[0].VolumeMounts {
		if mount.Name == name {
			return true
		}
	}
	return false
}
