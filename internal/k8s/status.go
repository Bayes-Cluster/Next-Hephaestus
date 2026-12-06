package k8s

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

type workload struct {
	object meta.Object
	kind   string
	status string
}

func (m *Jobs) getObject(ctx context.Context, ns, name string) (workload, error) {
	set, err := m.dynamic.Resource(JobSets).Namespace(ns).Get(ctx, name, meta.GetOptions{})
	if err == nil {
		return describeJobSet(set), nil
	}
	if !apie.IsNotFound(err) {
		return workload{}, err
	}
	return workload{}, apie.NewNotFound(schema.GroupResource{Resource: "jobs"}, name)
}

func jobSetChild(job *batch.Job) bool {
	owner := meta.GetControllerOf(job)
	return owner != nil && owner.Kind == jobSetKind && owner.APIVersion == jobSetVersion
}

func describeJob(j *batch.Job) workload {
	w := workload{object: j, kind: api.KindJob, status: "Pending"}
	for _, c := range j.Status.Conditions {
		if c.Status != core.ConditionTrue {
			continue
		}
		switch c.Type {
		case batch.JobComplete:
			w.status = "Succeeded"
			return w
		case batch.JobFailed:
			w.status = "Failed"
			return w
		}
	}
	if j.Status.Active > 0 {
		w.status = "Running"
	}
	return w
}

func describeJobSet(j *unstructured.Unstructured) workload {
	w := workload{object: j, kind: api.KindJob, status: "Pending"}
	conditions, _, _ := unstructured.NestedSlice(j.Object, "status", "conditions")
	for _, raw := range conditions {
		c, _ := raw.(map[string]any)
		if c["status"] != "True" {
			continue
		}
		switch c["type"] {
		case "Completed":
			w.status = "Succeeded"
			return w
		case "Failed":
			w.status = "Failed"
			return w
		case "Suspended":
			w.status = "Queued"
		}
	}
	if suspended, _, _ := unstructured.NestedBool(j.Object, "spec", "suspend"); suspended {
		w.status = "Queued"
	}
	return w
}

func jobInfo(o meta.Object, kind, status string) api.JobInfo {
	j := api.JobInfo{Name: o.GetName(), UID: string(o.GetUID()), Kind: kind, Flavor: o.GetLabels()[flavorLabel], Queue: o.GetLabels()[queueLabel], Status: status, Pods: []api.PodStatusInfo{}}
	j.CloneConfig = decodeCloneConfig(o.GetAnnotations())
	j.Group = o.GetLabels()[groupLabel]
	if set, ok := o.(*unstructured.Unstructured); ok {
		replicated, _, _ := unstructured.NestedSlice(set.Object, "spec", "replicatedJobs")
		if len(replicated) > 0 {
			if entry, ok := replicated[0].(map[string]any); ok {
				if parallelism, found, _ := unstructured.NestedInt64(entry, "template", "spec", "parallelism"); found {
					j.Replicas = ptr.To(int32(parallelism))
				}
			}
		}
	}
	if ts := o.GetCreationTimestamp(); !ts.IsZero() {
		j.CreatedAt = &ts.Time
	}
	return j
}

func (m *Jobs) ListJobs(ctx context.Context, ns string, options api.JobListOptions) ([]api.JobInfo, error) {
	sets, err := m.listDynamic(ctx, JobSets, ns, meta.ListOptions{})
	if err != nil && !apie.IsNotFound(err) {
		return nil, err
	}
	if sets == nil {
		sets = &unstructured.UnstructuredList{}
	}
	all := make([]workload, 0, len(sets.Items))
	for i := range sets.Items {
		all = append(all, describeJobSet(&sets.Items[i]))
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i].object.GetCreationTimestamp(), all[j].object.GetCreationTimestamp()
		if a.Equal(&b) {
			return all[i].object.GetName() < all[j].object.GetName()
		}
		return b.Before(&a)
	})
	limit := options.Limit
	if options.Status == "" && limit > 0 && limit < len(all) {
		all = all[:limit]
	}
	results, err := m.enrich(ctx, ns, all)
	if err != nil || options.Status == "" {
		return results, err
	}
	results = slices.DeleteFunc(results, func(job api.JobInfo) bool {
		return !strings.EqualFold(options.Status, job.Status)
	})
	if limit > 0 && limit < len(results) {
		results = results[:limit]
	}
	return results, nil
}

func (m *Jobs) GetJob(ctx context.Context, ns, name string) (api.JobInfo, error) {
	return m.getJob(ctx, ns, name, "", "", false)
}

func (m *Jobs) GetGroupJob(ctx context.Context, ns, name, group, uid string) (api.JobInfo, error) {
	return m.getJob(ctx, ns, name, group, uid, true)
}

func (m *Jobs) getJob(ctx context.Context, ns, name, group, uid string, scoped bool) (api.JobInfo, error) {
	w, err := m.getObject(ctx, ns, name)
	if err != nil {
		return api.JobInfo{}, err
	}
	if uid != "" && string(w.object.GetUID()) != uid {
		return api.JobInfo{}, apie.NewNotFound(schema.GroupResource{Resource: "jobs"}, name)
	}
	if scoped && w.object.GetLabels()[groupLabel] != group {
		return api.JobInfo{}, apie.NewNotFound(schema.GroupResource{Resource: "jobs"}, name)
	}
	jobs, err := m.enrich(ctx, ns, []workload{w})
	if err != nil {
		return api.JobInfo{}, err
	}
	return jobs[0], nil
}

func (m *Jobs) DeleteJob(ctx context.Context, ns, name, expectedUID string) error {
	w, err := m.getObject(ctx, ns, name)
	if err != nil {
		return err
	}
	uid := w.object.GetUID()
	if expectedUID != "" && expectedUID != string(uid) {
		return api.Error{Code: "CONFLICT", Message: "Job instance changed. Reopen the job to continue."}
	}
	return m.deleteObject(ctx, ns, name, uid)
}

type ownerKey struct {
	kind string
	name string
	uid  types.UID
}

func (m *Jobs) enrich(ctx context.Context, ns string, jobs []workload) ([]api.JobInfo, error) {
	results := make([]api.JobInfo, 0, len(jobs))
	if len(jobs) == 0 {
		return results, nil
	}
	var podOptions meta.ListOptions
	if len(jobs) == 1 {
		podOptions.LabelSelector = labels.Set{jobSetLabel: jobs[0].object.GetName()}.String()
	}
	pods, err := m.listPods(ctx, ns, podOptions)
	if err != nil {
		return nil, err
	}
	workloads, err := m.listDynamic(ctx, m.workloadResource(), ns, meta.ListOptions{})
	if err != nil && !apie.IsNotFound(err) {
		return nil, err
	}
	setOwners := map[types.UID]types.UID{}
	children, err := m.listJobs(ctx, ns, meta.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, child := range children.Items {
		if jobSetChild(&child) {
			setOwners[child.UID] = meta.GetControllerOf(&child).UID
		}
	}
	setByName := map[string]types.UID{}
	for _, w := range jobs {
		setByName[w.object.GetName()] = w.object.GetUID()
	}
	podsBySet := map[types.UID][]api.PodStatusInfo{}
	for _, p := range pods.Items {
		// Attribute by the owning child Job's UID first; a pod whose child left
		// the map falls back to the set-name label, but only with the object's
		// own UID label (or none) and never while terminating — a cancelled
		// namesake's pods must not attribute to the resubmitted JobSet.
		var set types.UID
		if owner := meta.GetControllerOf(&p); owner != nil && owner.Kind == "Job" {
			set = setOwners[owner.UID]
		}
		if set == "" && p.DeletionTimestamp == nil {
			uid, listed := setByName[p.Labels[jobSetLabel]]
			if listed {
				if podUID := p.Labels[jobSetUIDLabel]; podUID == "" || podUID == string(uid) {
					set = uid
				}
			}
		}
		if set != "" {
			podsBySet[set] = append(podsBySet[set], podStatus(p))
		}
	}
	admission := map[ownerKey]*api.AdmissionInfo{}
	if workloads != nil {
		for _, w := range workloads.Items {
			for _, owner := range w.GetOwnerReferences() {
				admission[ownerKey{owner.Kind, owner.Name, owner.UID}] = admissionStatus(w)
			}
		}
	}
	for _, w := range jobs {
		j := jobInfo(w.object, w.kind, w.status)
		key := ownerKey{jobSetKind, j.Name, w.object.GetUID()}
		list := podsBySet[w.object.GetUID()]
		for _, pod := range list {
			if j.Status == "Pending" && pod.Phase == string(core.PodRunning) {
				j.Status = "Running"
			}
		}
		if len(list) > 0 {
			sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
			j.Pods = list
		}
		j.Admission = admission[key]
		if j.Status == "Queued" || j.Status == "Pending" && j.Queue != "" && (j.Admission == nil || !j.Admission.Admitted) {
			j.Status = "Queued"
			if j.Admission == nil {
				j.Admission = &api.AdmissionInfo{Reason: "WaitingForWorkload"}
			}
		}
		results = append(results, j)
	}
	return results, nil
}

func podStatus(p core.Pod) api.PodStatusInfo {
	result := api.PodStatusInfo{Name: p.Name, UID: string(p.UID), Phase: string(p.Status.Phase), Reason: p.Status.Reason, Replica: p.Annotations["batch.kubernetes.io/job-completion-index"]}
	if dir := p.Annotations[workspaceLogAnnotation]; dir != "" {
		result.LogPath = dir + "/" + p.Name + ".log"
	}
	main := containerName
	if len(p.Spec.Containers) == 1 {
		main = p.Spec.Containers[0].Name
	}
	for _, c := range append(p.Status.InitContainerStatuses, p.Status.ContainerStatuses...) {
		if s := c.State.Terminated; s != nil && (c.Name == main || s.ExitCode != 0) {
			exit := s.ExitCode
			result.ExitCode = &exit
			if s.Reason != "" {
				result.Reason = s.Reason
			}
		} else if s := c.State.Waiting; s != nil && result.Reason == "" {
			result.Reason = s.Reason
		}
	}
	return result
}

func admissionStatus(w unstructured.Unstructured) *api.AdmissionInfo {
	out := &api.AdmissionInfo{}
	out.ClusterQueue, _, _ = unstructured.NestedString(w.Object, "status", "admission", "clusterQueue")
	conditions, _, _ := unstructured.NestedSlice(w.Object, "status", "conditions")
	priority := 0
	for _, raw := range conditions {
		c, _ := raw.(map[string]any)
		rank := 0
		switch c["type"] {
		case "Admitted":
			out.Admitted = c["status"] == "True"
			rank = 2
		case "QuotaReserved":
			if c["status"] == "False" {
				rank = 3
			}
		case "Evicted", "Requeued":
			if c["status"] == "True" {
				rank = 1
			}
		}
		if rank > priority {
			priority = rank
			out.Reason, _ = c["reason"].(string)
			out.Message, _ = c["message"].(string)
		}
	}
	return out
}

// GetQuota reports the LocalQueue of a group inside a tenant namespace and the ClusterQueue it
// routes to.
func (m *Observer) GetQuota(ctx context.Context, ns, group string) (api.QuotaResponse, error) {
	t := m.cfg.Tenant
	lq, err := m.dynamic.Resource(tenant.KueueResource(t.KueueAPIVersion, "localqueues")).Namespace(ns).Get(ctx, config.QueueName(group), meta.GetOptions{})
	if err != nil {
		return api.QuotaResponse{}, err
	}
	cluster, _, _ := unstructured.NestedString(lq.Object, "spec", "clusterQueue")
	if cluster == "" {
		return api.QuotaResponse{}, fmt.Errorf("LocalQueue has no ClusterQueue")
	}
	cq, err := m.dynamic.Resource(tenant.KueueResource(t.KueueAPIVersion, "clusterqueues")).Get(ctx, cluster, meta.GetOptions{})
	if err != nil {
		return api.QuotaResponse{}, err
	}
	local, global := queueInfo(lq), queueInfo(cq)
	global.Cohort = tenant.Cohort(cq)
	groups, _, _ := unstructured.NestedSlice(cq.Object, "spec", "resourceGroups")
	for _, raw := range groups {
		group, _ := raw.(map[string]any)
		flavors, _, _ := unstructured.NestedSlice(group, "flavors")
		for flavor, resources := range quantities(flavors, "nominalQuota") {
			if global.NominalQuota == nil {
				global.NominalQuota = map[string]map[string]string{}
			}
			if global.NominalQuota[flavor] == nil {
				global.NominalQuota[flavor] = map[string]string{}
			}
			for name, q := range resources {
				global.NominalQuota[flavor][name] = q
			}
		}
	}
	return api.QuotaResponse{LocalQueue: local, ClusterQueue: global}, nil
}

func queueInfo(q *unstructured.Unstructured) api.QueueInfo {
	out := api.QueueInfo{Name: q.GetName()}
	out.PendingWorkloads, _, _ = unstructured.NestedInt64(q.Object, "status", "pendingWorkloads")
	out.ReservingWorkloads, _, _ = unstructured.NestedInt64(q.Object, "status", "reservingWorkloads")
	out.AdmittedWorkloads, _, _ = unstructured.NestedInt64(q.Object, "status", "admittedWorkloads")
	usage, found, _ := unstructured.NestedSlice(q.Object, "status", "flavorsUsage")
	if !found {
		usage, _, _ = unstructured.NestedSlice(q.Object, "status", "flavorUsage")
	}
	reserved, _, _ := unstructured.NestedSlice(q.Object, "status", "flavorsReservation")
	out.Usage = quantities(usage, "total")
	out.Reservation = quantities(reserved, "total")
	return out
}

func forEachFlavor(flavors []any, visit func(string, []any)) {
	for _, raw := range flavors {
		flavor, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(flavor, "name")
		resources, _, _ := unstructured.NestedSlice(flavor, "resources")
		visit(name, resources)
	}
}

func quantities(flavors []any, field string) map[string]map[string]string {
	out := map[string]map[string]string{}
	forEachFlavor(flavors, func(name string, resources []any) {
		if name == "" {
			return
		}
		for _, raw := range resources {
			resource, _ := raw.(map[string]any)
			r, _ := resource["name"].(string)
			if r == "" {
				continue
			}
			var value string
			switch q := resource[field].(type) {
			case string:
				value = q
			case int64:
				value = strconv.FormatInt(q, 10)
			case float64:
				value = strconv.FormatFloat(q, 'f', -1, 64)
			}
			if value == "" {
				continue
			}
			if out[name] == nil {
				out[name] = map[string]string{}
			}
			out[name][r] = value
		}
	})
	return out
}
