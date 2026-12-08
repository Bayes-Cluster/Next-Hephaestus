package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	yamlv3 "gopkg.in/yaml.v3"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"
)

var Workflows = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}

const workflowVersion = "argoproj.io/v1alpha1"

// Only these fields can cross from a submitted manifest into Argo.
type workflowManifest struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Entrypoint  string             `json:"entrypoint"`
		Templates   []workflowTemplate `json:"templates"`
		Parallelism int                `json:"parallelism,omitempty"`
	} `json:"spec"`
}

type workflowTemplate struct {
	Mounts    []api.MountSpec    `json:"-"`
	Name      string             `json:"name"`
	Container *workflowContainer `json:"container,omitempty"`
	DAG       *workflowDAG       `json:"dag,omitempty"`
	Steps     [][]workflowTask   `json:"steps,omitempty"`
}

type workflowContainer struct {
	Image   string   `json:"image,omitempty"`
	Command []string `json:"command"`
	Args    []string `json:"args,omitempty"`
	Env     []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"env,omitempty"`
}

type workflowDAG struct {
	Tasks []workflowTask `json:"tasks"`
}

type workflowTask struct {
	Name         string   `json:"name"`
	Template     string   `json:"template"`
	Dependencies []string `json:"dependencies,omitempty"`
}

func parseWorkflow(req api.SubmitWorkflowRequest) (workflowManifest, error) {
	var manifest workflowManifest
	switch {
	case req.ManifestYAML != "" && len(req.Steps) == 0 && len(req.DAG) == 0:
		if len(req.ManifestYAML) > 256<<10 {
			return manifest, invalid("workflow manifest exceeds 256 KiB")
		}
		data, err := yaml.YAMLToJSONStrict([]byte(req.ManifestYAML))
		if err != nil {
			return manifest, invalid("invalid workflow YAML or JSON")
		}
		// YAMLToJSONStrict reads one document. Reject trailing documents explicitly.
		yamlDecoder := yamlv3.NewDecoder(strings.NewReader(req.ManifestYAML))
		var document yamlv3.Node
		if err := yamlDecoder.Decode(&document); err != nil {
			return manifest, invalid("invalid workflow manifest")
		}
		if err := yamlDecoder.Decode(&document); !errors.Is(err, io.EOF) {
			return manifest, invalid("workflow manifest must contain one document")
		}
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&manifest); err != nil {
			return manifest, invalid("unsupported workflow manifest: %s", err)
		}
		if manifest.APIVersion != workflowVersion || manifest.Kind != "Workflow" {
			return manifest, invalid("manifest must be an argoproj.io/v1alpha1 Workflow")
		}
	case req.ManifestYAML == "" && (len(req.Steps) == 0) != (len(req.DAG) == 0):
		manifest.Spec.Entrypoint = "pipeline"
		root := workflowTemplate{Name: "pipeline"}
		steps := req.Steps
		if len(req.DAG) != 0 {
			root.DAG = &workflowDAG{}
			steps = req.DAG
		}
		for i, step := range steps {
			template := "task-" + step.Name
			manifest.Spec.Templates = append(manifest.Spec.Templates, workflowTemplate{Name: template, Mounts: step.Mounts,
				Container: &workflowContainer{Image: step.Image, Command: step.Command, Args: step.Args}})
			task := workflowTask{Name: step.Name, Template: template, Dependencies: step.Dependencies}
			if root.DAG != nil {
				root.DAG.Tasks = append(root.DAG.Tasks, task)
			} else {
				if len(task.Dependencies) > 0 {
					return manifest, invalid("steps are sequential; use dag for dependencies")
				}
				root.Steps = append(root.Steps, []workflowTask{task})
			}
			if i >= 99 {
				return manifest, invalid("workflow may contain at most 99 structured steps")
			}
		}
		manifest.Spec.Templates = append(manifest.Spec.Templates, root)
	default:
		return manifest, invalid("provide exactly one of manifest_yaml, steps, or dag")
	}
	if req.Name != "" {
		manifest.Metadata.Name = req.Name
	}
	return manifest, validateWorkflow(manifest)
}

func validateWorkflow(manifest workflowManifest) error {
	spec := manifest.Spec
	if len(spec.Templates) == 0 || len(spec.Templates) > 100 || spec.Parallelism < 0 {
		return invalid("invalid workflow templates or parallelism")
	}
	templates := map[string]workflowTemplate{}
	for _, t := range spec.Templates {
		types := 0
		if t.Container != nil {
			types++
			if len(t.Container.Command) == 0 || strings.TrimSpace(t.Container.Command[0]) == "" {
				return invalid("template %q requires an explicit command", t.Name)
			}
		}
		if t.DAG != nil && len(t.DAG.Tasks) != 0 {
			types++
		}
		if len(t.Steps) != 0 {
			types++
		}
		if !config.IsLabel(t.Name) || templates[t.Name].Name != "" || types != 1 {
			return invalid("invalid or duplicate workflow template %q", t.Name)
		}
		templates[t.Name] = t
	}
	if templates[spec.Entrypoint].Name == "" {
		return invalid("workflow entrypoint must name a template")
	}
	graph := map[string][]string{}
	for _, t := range spec.Templates {
		tasks := slices.Concat(t.Steps...)
		if t.DAG != nil {
			tasks = t.DAG.Tasks
		}
		dependencies := map[string][]string{}
		for _, task := range tasks {
			if _, exists := dependencies[task.Name]; exists || !config.IsLabel(task.Name) ||
				templates[task.Template].Name == "" || (t.DAG == nil && len(task.Dependencies) != 0) {
				return invalid("invalid or duplicate workflow task %q", task.Name)
			}
			graph[t.Name] = append(graph[t.Name], task.Template)
			dependencies[task.Name] = task.Dependencies
		}
		for _, deps := range dependencies {
			for _, name := range deps {
				if _, exists := dependencies[name]; !exists {
					return invalid("unknown DAG dependency %q", name)
				}
			}
		}
		if cyclic(dependencies) {
			return invalid("workflow DAG contains a cycle")
		}
	}
	if cyclic(graph) {
		return invalid("workflow templates contain a cycle")
	}
	return nil
}

func cyclic(graph map[string][]string) bool {
	visiting, visited := map[string]bool{}, map[string]bool{}
	var visit func(string) bool
	visit = func(node string) bool {
		if visiting[node] {
			return true
		}
		if visited[node] {
			return false
		}
		visiting[node] = true
		for _, child := range graph[node] {
			if visit(child) {
				return true
			}
		}
		delete(visiting, node)
		visited[node] = true
		return false
	}
	for node := range graph {
		if visit(node) {
			return true
		}
	}
	return false
}

func (m *WorkflowService) SubmitWorkflow(ctx context.Context, ns string, req api.SubmitWorkflowRequest, token string, username ...string) (api.WorkflowInfo, error) {
	settings := m.dataStore.EffectiveSettings(ctx, m.cfg)
	var prefetch []core.Secret
	defer m.lockTenantStorage(ns, false)()
	group, err := requestGroup(ctx)
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	manifest, err := parseWorkflow(req)
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	name := manifest.Metadata.Name
	if name == "" {
		name, err = randomName("workflow-")
		if err != nil {
			return api.WorkflowInfo{}, err
		}
	}
	if !config.IsLabel(name) {
		return api.WorkflowInfo{}, invalid("invalid workflow name")
	}
	catalog, err := store.ResolveCatalog(ctx, m.dataStore, m.cfg)
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	if req.Flavor == "" {
		for _, f := range catalog.Flavors {
			profile := config.Governance(ctx).IsolationProfile
			if f.GPU == 0 && slices.Contains(f.SupportedKinds, api.KindWorkflow) &&
				(profile == "" || profile == f.IsolationProfile) {
				req.Flavor = f.Name
				break
			}
		}
	}
	f, err := resolveFlavor(ctx, catalog.Flavors, req.Flavor, api.KindWorkflow)
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	git := api.GitContext{RepoURL: req.RepoURL, CommitSHA: req.Commit, Patch: req.Patch}
	var auth gitAuth
	if git.RepoURL != "" {
		git, auth, err = m.jobs.gitCloneInput(ctx, &settings, git, token, ns)
		if err != nil {
			return api.WorkflowInfo{}, err
		}
	} else {
		if git.CommitSHA != "" || git.Patch != "" {
			return api.WorkflowInfo{}, invalid("commit and patch require repo_url")
		}
	}
	token = auth.token
	input, err := randomName("heph-git-")
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	templates := make([]any, 0, len(manifest.Spec.Templates))
	var volumes []core.Volume
	for _, t := range manifest.Spec.Templates {
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&t)
		if err != nil {
			return api.WorkflowInfo{}, err
		}
		if c := t.Container; c != nil {
			requestedImage := c.Image
			if requestedImage == "" {
				requestedImage = req.Image
			}
			image, err := resolveImage(catalog.Images, requestedImage, true)
			if err != nil {
				return api.WorkflowInfo{}, err
			}
			env := map[string]string{}
			maps.Copy(env, req.Env)
			for _, item := range c.Env {
				env[item.Name] = item.Value
			}
			for key := range env {
				if strings.HasPrefix(key, "ARGO_") {
					return api.WorkflowInfo{}, invalid("ARGO_ environment variables are reserved")
				}
			}
			datasets, err := m.jobs.datasets(ctx, req.Datasets, env)
			if err != nil {
				return api.WorkflowInfo{}, err
			}
			opts := req.WorkloadStorage
			opts.Mounts = slices.Concat(opts.Mounts, t.Mounts)
			p := m.jobs.podTemplate(api.SubmitJobRequest{Command: c.Command, Env: env, Git: git, WorkloadStorage: opts}, f, image.Image, gitInputs{name: input, auth: auth, clone: jobCloneSpec()}, datasets).Spec
			if err := m.storage.applyStorage(ctx, settings.Server, ns, opts, f, false, &p, &prefetch); err != nil {
				return api.WorkflowInfo{}, err
			}
			main := p.Containers[0]
			main.Name, main.Args = "main", c.Args
			raw["container"], err = runtime.DefaultUnstructuredConverter.ToUnstructured(&main)
			if err != nil {
				return api.WorkflowInfo{}, err
			}
			volumes, err = appendWorkflowStorage(raw, volumes, p)
			if err != nil {
				return api.WorkflowInfo{}, err
			}
			patch, err := workflowPodPatch(p)
			if err != nil {
				return api.WorkflowInfo{}, err
			}
			raw["podSpecPatch"] = patch
		}
		templates = append(templates, raw)
	}
	volumeList := make([]any, 0, len(volumes))
	for _, v := range volumes {
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&v)
		if err != nil {
			return api.WorkflowInfo{}, err
		}
		volumeList = append(volumeList, raw)
	}
	withInputs := req.Patch != "" || token != "" || len(prefetch) > 0
	// Argo reads the queue from the Workflow and from every Pod it renders.
	queue := config.QueueName(group.ID)
	podMetadata := map[string]any{"labels": map[string]any{queueLabel: queue, groupLabel: group.ID, managedLabel: managedValue, kindLabel: api.KindWorkflow, flavorLabel: f.Name, meterNameLabel: name}}
	rates := rateAnnotations(catalog.Version, f, m.cfg.Billing.CardMemoryMiB)
	if rates != nil {
		annotations := make(map[string]any, len(rates))
		for key, value := range rates {
			annotations[key] = value
		}
		podMetadata["annotations"] = annotations
	}
	spec := map[string]any{"entrypoint": manifest.Spec.Entrypoint, "templates": templates, "volumes": volumeList,
		"suspend": withInputs, "archiveLogs": false, "serviceAccountName": tenant.WorkflowExecutor,
		"podMetadata": podMetadata}
	if manifest.Spec.Parallelism > 0 {
		spec["parallelism"] = int64(manifest.Spec.Parallelism)
	}
	// The same finished-workload retention the JobSet backend uses cleans up ended Workflows
	// and their pods; Argo's own TTL controller does the deletion.
	if settings.Workload.FinishedTTLSeconds > 0 {
		spec["ttlStrategy"] = map[string]any{"secondsAfterCompletion": int64(settings.Workload.FinishedTTLSeconds)}
	}
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": workflowVersion, "kind": "Workflow", "spec": spec}}
	obj.SetName(name)
	obj.SetNamespace(ns)
	obj.SetLabels(map[string]string{queueLabel: queue, groupLabel: group.ID, flavorLabel: f.Name, managedLabel: managedValue})
	obj.SetAnnotations(rates)
	if withInputs {
		// The marker arms the submission sweep: Kueue also suspends Workflows, but only this
		// annotation says the suspend is the submission's, waiting for its inputs.
		annotations := obj.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[inputsPendingAnnotation] = name
		obj.SetAnnotations(annotations)
	}
	if m.historyStore != nil {
		obj.SetFinalizers([]string{historyFinalizer})
	}
	client := m.dynamic.Resource(Workflows).Namespace(ns)
	obj, err = client.Create(ctx, obj, meta.CreateOptions{})
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	if withInputs {
		uid := obj.GetUID()
		err = m.transfers.createPrefetch(ctx, ns, prefetch, workflowVersion, "Workflow", obj)
		if err == nil {
			err = m.jobs.createGitInputs(ctx, ns, input, req.Patch, token, workflowVersion, "Workflow", obj, username...)
		}
		if err == nil {
			err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current, err := client.Get(ctx, name, meta.GetOptions{})
				if err != nil {
					return err
				}
				if current.GetUID() != uid {
					return apie.NewNotFound(Workflows.GroupResource(), name)
				}
				// The inputs are in place: the sweep marker goes with the suspend.
				unstructured.RemoveNestedField(current.Object, "metadata", "annotations", inputsPendingAnnotation)
				if err := unstructured.SetNestedField(current.Object, false, "spec", "suspend"); err != nil {
					return err
				}
				_, err = client.Update(ctx, current, meta.UpdateOptions{})
				return err
			})
		}
		if err != nil {
			return api.WorkflowInfo{}, rollbackSubmission(ctx, err, func(cleanup context.Context) error {
				return client.Delete(cleanup, name, workflowDeleteOptions(obj))
			})
		}
	}
	m.recordJob(ctx, obj, false)
	return workflowInfo(obj, nil), nil
}

func appendWorkflowStorage(template map[string]any, volumes []core.Volume, pod core.PodSpec) ([]core.Volume, error) {
	inits, _, err := unstructured.NestedSlice(template, "initContainers")
	if err != nil {
		return nil, err
	}
	for _, init := range pod.InitContainers {
		container, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&init)
		if err != nil {
			return nil, err
		}
		inits = append(inits, container)
	}
	if len(inits) > 0 {
		template["initContainers"] = inits
	}
	for _, volume := range pod.Volumes {
		index := slices.IndexFunc(volumes, func(existing core.Volume) bool { return existing.Name == volume.Name })
		if index < 0 {
			volumes = append(volumes, volume)
		} else if !reflect.DeepEqual(volumes[index], volume) {
			return nil, invalid("conflicting workflow volumes named %q", volume.Name)
		}
	}
	return volumes, nil
}

// Apply the projected credential after Argo builds the emissary Pod. Only
// Argo's wait and init containers can read its namespace-scoped token.
func workflowPodPatch(p core.PodSpec) (string, error) {
	const volume = "heph-executor-token"
	mounts := []core.VolumeMount{{Name: volume, MountPath: "/var/run/secrets/kubernetes.io/serviceaccount", ReadOnly: true}}
	security := p.Containers[0].SecurityContext
	executor := func(name string) map[string]any {
		return map[string]any{"name": name, "securityContext": security, "volumeMounts": mounts}
	}
	patch := map[string]any{
		"automountServiceAccountToken": false, "enableServiceLinks": false,
		"containers":     []any{executor("wait")},
		"initContainers": []any{executor("init")},
		"volumes": []core.Volume{{Name: volume, VolumeSource: core.VolumeSource{Projected: &core.ProjectedVolumeSource{
			Sources: []core.VolumeProjection{
				{ServiceAccountToken: &core.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: ptr.To(int64(3600))}},
				{ConfigMap: &core.ConfigMapProjection{LocalObjectReference: core.LocalObjectReference{Name: "kube-root-ca.crt"}, Items: []core.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}}}},
				{DownwardAPI: &core.DownwardAPIProjection{Items: []core.DownwardAPIVolumeFile{{Path: "namespace", FieldRef: &core.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.namespace"}}}}},
			},
		}}}},
	}
	if p.RuntimeClassName != nil {
		patch["runtimeClassName"] = *p.RuntimeClassName
	}
	if len(p.NodeSelector) != 0 {
		patch["nodeSelector"] = p.NodeSelector
	}
	if len(p.Tolerations) != 0 {
		patch["tolerations"] = p.Tolerations
	}
	data, err := json.Marshal(patch)
	return string(data), err
}

func workflowDeleteOptions(obj *unstructured.Unstructured) meta.DeleteOptions {
	uid := obj.GetUID()
	return meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &uid}, PropagationPolicy: ptr.To(meta.DeletePropagationBackground)}
}

func (m *WorkflowService) TerminateWorkflow(ctx context.Context, ns, name string) error {
	client := m.dynamic.Resource(Workflows).Namespace(ns)
	var uid types.UID
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		obj, err := m.workflow(ctx, ns, name)
		if err != nil {
			return err
		}
		if uid != "" && obj.GetUID() != uid {
			return apie.NewNotFound(Workflows.GroupResource(), name)
		}
		uid = obj.GetUID()
		shutdown, _, _ := unstructured.NestedString(obj.Object, "spec", "shutdown")
		if shutdown == "Terminate" {
			return nil
		}
		phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
		switch phase {
		case "Succeeded", "Failed", "Error":
			return api.Error{Code: "CONFLICT", Message: "workflow has already completed"}
		}
		if err := unstructured.SetNestedField(obj.Object, "Terminate", "spec", "shutdown"); err != nil {
			return err
		}
		_, err = client.Update(ctx, obj, meta.UpdateOptions{})
		return err
	})
}

func (m *WorkflowService) DeleteWorkflow(ctx context.Context, ns, name string) error {
	obj, err := m.workflow(ctx, ns, name)
	if err != nil {
		return err
	}
	return m.dynamic.Resource(Workflows).Namespace(ns).Delete(ctx, name, workflowDeleteOptions(obj))
}

func (m *WorkflowService) workflow(ctx context.Context, ns, name string) (*unstructured.Unstructured, error) {
	if !config.IsLabel(name) {
		return nil, invalid("invalid workflow name")
	}
	obj, err := m.getDynamic(ctx, Workflows, ns, name)
	if err == nil && obj.GetLabels()[managedLabel] != managedValue {
		return nil, apie.NewNotFound(Workflows.GroupResource(), name)
	}
	return obj, err
}

func (m *WorkflowService) GetWorkflow(ctx context.Context, ns, name string) (api.WorkflowInfo, error) {
	obj, err := m.workflow(ctx, ns, name)
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	pods, err := m.client.CoreV1().Pods(ns).List(ctx, meta.ListOptions{
		LabelSelector: labels.Set{"workflows.argoproj.io/workflow": obj.GetName()}.String()})
	if err != nil {
		return api.WorkflowInfo{}, err
	}
	return workflowInfo(obj, pods.Items), nil
}

func (m *WorkflowService) ListWorkflows(ctx context.Context, ns string) ([]api.WorkflowInfo, error) {
	list, err := m.listDynamic(ctx, Workflows, ns, meta.ListOptions{
		LabelSelector: labels.Set{managedLabel: managedValue}.String()})
	if apie.IsNotFound(err) {
		return []api.WorkflowInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]api.WorkflowInfo, 0, len(list.Items))
	if len(list.Items) == 0 {
		return out, nil
	}
	pods, err := m.client.CoreV1().Pods(ns).List(ctx, meta.ListOptions{
		LabelSelector: labels.Set{managedLabel: managedValue}.String()})
	if err != nil {
		return nil, err
	}
	for i := range list.Items {
		out = append(out, workflowInfo(&list.Items[i], pods.Items))
	}
	slices.SortFunc(out, func(a, b api.WorkflowInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func workflowInfo(obj *unstructured.Unstructured, pods []core.Pod) api.WorkflowInfo {
	out := api.WorkflowInfo{Name: obj.GetName(), UID: string(obj.GetUID()), Group: obj.GetLabels()[groupLabel], CreatedAt: obj.GetCreationTimestamp().Time, Nodes: []api.WorkflowNode{}}
	out.Status, _, _ = unstructured.NestedString(obj.Object, "status", "phase")
	if out.Status == "" {
		out.Status = "Pending"
	}
	// Termination is requested, not done: the phase keeps Running until the executor drains
	// the pods, so say Terminating while it is on the way down.
	if shutdown, _, _ := unstructured.NestedString(obj.Object, "spec", "shutdown"); shutdown == "Terminate" &&
		out.Status != "Succeeded" && out.Status != "Failed" && out.Status != "Error" {
		out.Status = "Terminating"
	}
	if s, _, _ := unstructured.NestedString(obj.Object, "status", "finishedAt"); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil && !t.IsZero() {
			out.FinishedAt = &t
		}
	}
	podNames := map[string]string{}
	for _, pod := range pods {
		if owner := meta.GetControllerOf(&pod); owner != nil && owner.Kind == "Workflow" &&
			owner.APIVersion == workflowVersion && owner.Name == obj.GetName() && owner.UID == obj.GetUID() {
			id := pod.Annotations["workflows.argoproj.io/node-id"]
			if id == "" {
				id = pod.Name
			}
			podNames[id] = pod.Name
		}
	}
	nodes, _, _ := unstructured.NestedMap(obj.Object, "status", "nodes")
	for id, value := range nodes {
		node, ok := value.(map[string]any)
		if !ok {
			continue
		}
		get := func(key string) string { result, _ := node[key].(string); return result }
		out.Nodes = append(out.Nodes, api.WorkflowNode{ID: id, Name: get("name"), DisplayName: get("displayName"),
			Type: get("type"), Phase: get("phase"), PodName: podNames[id], Message: get("message")})
	}
	slices.SortFunc(out.Nodes, func(a, b api.WorkflowNode) int { return strings.Compare(a.ID, b.ID) })
	return out
}
