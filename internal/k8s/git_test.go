package k8s

import (
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestSubmitGitCloneRoute(t *testing.T) {
	cfg, err := config.Load("../../configs/server.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const internal = "http://gitea.hephaestus-system.svc.cluster.local:3000"
	cfg.Git.InternalCloneURL = internal
	cfg.Auth.IssuerURL = "https://login.example.com"
	cfg.Directory.Gitea.PublicURL = "http://gitea.example.com"
	cfg.Git.AllowedHosts = []string{"gitea.hephaestus-system.svc.cluster.local", "gitea.example.com", "github.com", "git.example.com", "login.example.com"}
	cfg.Git.CredentialHosts = []string{"git.example.com", "gitea.hephaestus-system.svc.cluster.local"}

	for _, tc := range []struct {
		name, repo, clone string
		withToken         bool
	}{
		{"managed", "http://GITEA.EXAMPLE.COM:80/alice/re%70o.git", internal + "/alice/re%70o.git", true},
		{"github", "https://github.com/alice/repo.git", "https://github.com/alice/repo.git", false},
		{"direct internal URL", internal + "/alice/repo.git", internal + "/alice/repo.git", false},
		{"direct internal HTTPS URL", "https://gitea.hephaestus-system.svc.cluster.local/alice/repo.git", "https://gitea.hephaestus-system.svc.cluster.local/alice/repo.git", false},
		{"issuer with separate managed origin", "https://login.example.com/alice/repo.git", "https://login.example.com/alice/repo.git", false},
		{"different managed port", "http://gitea.example.com:8080/alice/repo.git", "http://gitea.example.com:8080/alice/repo.git", false},
		{"different managed scheme", "https://gitea.example.com/alice/repo.git", "https://gitea.example.com/alice/repo.git", false},
		{"external HTTPS credential host", "https://git.example.com/alice/repo.git", "https://git.example.com/alice/repo.git", true},
		{"external HTTP credential host", "http://git.example.com/alice/repo.git", "http://git.example.com/alice/repo.git", false},
		{"external custom port", "https://git.example.com:8443/alice/repo.git", "https://git.example.com:8443/alice/repo.git", false},
		{"unapproved host", "https://unknown.example.com/alice/repo.git", "", false},
		{"userinfo", "http://git@gitea.example.com/alice/repo.git", "", false},
		{"query", "http://gitea.example.com/alice/repo.git?next=other", "", false},
		{"fragment", "http://gitea.example.com/alice/repo.git#main", "", false},
		{"invalid port", "http://gitea.example.com:65536/alice/repo.git", "", false},
		{"traversal", "http://gitea.example.com/alice/../repo.git", "", false},
		{"encoded traversal", "http://gitea.example.com/alice/%2e%2E/repo.git", "", false},
		{"double encoded traversal", "http://gitea.example.com/alice/%252e%252e/repo.git", "", false},
		{"encoded slash", "http://gitea.example.com/alice%2frepo.git", "", false},
		{"encoded backslash", "http://gitea.example.com/alice%5crepo.git", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			client := fake.NewSimpleClientset()
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
				map[schema.GroupVersionResource]string{JobSets: "JobSetList"})
			m := New(client, dyn, cfg)
			const ns, token = "u-alice", "test-oauth"
			req := api.SubmitJobRequest{Name: "git-route", Flavor: "cpu-small", Image: "pytorch-cpu", Command: []string{"true"},
				Git: api.GitContext{RepoURL: tc.repo, CommitSHA: strings.Repeat("a", 40)}}
			_, err := m.Jobs.SubmitJob(groupContext(ctx), ns, req, token, "cnb")
			if tc.clone == "" {
				if err == nil {
					t.Fatal("accepted an invalid or unapproved clone URL")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			set, err := dyn.Resource(JobSets).Namespace(ns).Get(ctx, req.Name, meta.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			replicated, _, _ := unstructured.NestedSlice(set.Object, "spec", "replicatedJobs")
			template, _, _ := unstructured.NestedMap(replicated[0].(map[string]any), "template")
			var jobTemplate batch.JobTemplateSpec
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(template, &jobTemplate); err != nil {
				t.Fatal(err)
			}
			pod := jobTemplate.Spec.Template.Spec
			init := pod.InitContainers[0]
			if init.Command[4] != tc.clone || !strings.Contains(init.Command[2], "http.followRedirects=false") {
				t.Fatalf("unexpected clone command %v", init.Command)
			}
			var mounted, volumeSet bool
			for _, mount := range init.VolumeMounts {
				if mount.Name == "git-auth" {
					mounted = mount.ReadOnly && mount.MountPath == "/git-auth"
				}
			}
			for _, volume := range pod.Volumes {
				if volume.Name == "git-auth" {
					volumeSet = volume.Secret != nil && ptr.Deref(volume.Secret.DefaultMode, 0) == 0400
				}
			}
			for _, mount := range pod.Containers[0].VolumeMounts {
				if mount.Name == "git-auth" {
					t.Fatal("workload container mounts Git credentials")
				}
			}
			secrets, err := client.CoreV1().Secrets(ns).List(ctx, meta.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if tc.withToken {
				if !mounted || !volumeSet || len(secrets.Items) != 1 || string(secrets.Items[0].Data["token"]) != token {
					t.Fatal("missing init-only Git credential")
				}
				if string(secrets.Items[0].Data["username"]) != "cnb" {
					t.Fatal("missing explicit Git username")
				}
			} else if mounted || volumeSet || len(secrets.Items) != 0 {
				t.Fatal("Git credentials were attached to an unauthorized route")
			}
		})
	}
}
