package k8s

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"strconv"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
)

func (m *DevPods) authorizeDevPodGroup(ctx context.Context, d *apps.Deployment) (api.Group, error) {
	if m.dataStore == nil {
		return api.Group{}, nil
	}
	groupID := d.Labels[groupLabel]
	if groupID == "" {
		// A DevPod without a billing group has none to bill: refuse the operation.
		return api.Group{}, api.Error{Code: "FORBIDDEN", Message: "DevPod has no billing group"}
	}
	tenant, err := m.dataStore.TenantByNamespace(ctx, d.Namespace)
	if err != nil {
		return api.Group{}, err
	}
	group, err := m.dataStore.SelectGroup(ctx, tenant.ID, groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return api.Group{}, api.Error{Code: "FORBIDDEN", Message: "Tenant has no membership in this DevPod's billing group."}
	}
	return group, err
}

func (m *DevPods) checkDevPodBilling(ctx context.Context, d *apps.Deployment, resize bool) (api.Group, error) {
	g, err := m.authorizeDevPodGroup(ctx, d)
	if err != nil {
		return api.Group{}, err
	}
	hold := api.Error{Code: "BILLING_HOLD", Message: "DevPod is on billing hold. Restore the group balance to resume."}
	if devStopReason(d) == stopBilling {
		return g, hold
	}
	if m.cfg.Billing.Mode != "prepaid" || m.dataStore == nil {
		return g, nil
	}
	if g.BillingState == "suspended" {
		return g, hold
	}
	if resize && g.BalanceMicros < 0 {
		return g, api.Error{Code: "INSUFFICIENT_BALANCE", Message: "Restore the group balance before resizing this DevPod."}
	}
	return g, nil
}

// archivedGroup refuses a group whose status is archived. Reads and the running workloads keep
// working; only new lifecycle activity is refused.
func archivedGroup(g api.Group) error {
	if g.Status == "archived" {
		return api.Error{Code: "CONFLICT", Message: "group is archived"}
	}
	return nil
}

func (m *DevPods) StopDevPod(ctx context.Context, ns, name string) (api.DevPodInfo, error) {
	return m.modifyDevPod(ctx, ns, name, func(d *apps.Deployment) (bool, error) {
		if devStopReason(d) == stopBilling {
			return false, nil
		}
		m.bindStoppingPod(ctx, d)
		setDevStopReason(d, stopManual)
		return true, nil
	})
}

func (m *DevPods) StartDevPod(ctx context.Context, ns, name string) (api.DevPodInfo, error) {
	d, err := m.devDeployment(ctx, ns, name)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	// The archived refusal precedes everything, including the running no-op below: an archived
	// group starts nothing, while its running DevPods keep running and stay reachable.
	g, err := m.checkDevPodBilling(ctx, d, false)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	if err := archivedGroup(g); err != nil {
		return api.DevPodInfo{}, err
	}
	if devStopReason(d) == "" {
		// An idempotent start resets nothing and answers the status the user sees.
		return m.describeDevPod(ctx, d, nil)
	}
	info, err := m.modifyDevPod(ctx, ns, name, func(d *apps.Deployment) (bool, error) {
		g, err := m.checkDevPodBilling(ctx, d, false)
		if err != nil {
			return false, err
		}
		// The group may have been archived between the read and the locked retry.
		if err := archivedGroup(g); err != nil {
			return false, err
		}
		startDevPodRun(d, time.Now())
		return true, nil
	})
	if err == nil {
		m.refreshPrefetchManifests(ctx, d)
	}
	return info, err
}

func (m *DevPods) UpdateDevPod(ctx context.Context, ns, name string, req api.UpdateDevPodRequest) (api.DevPodInfo, error) {
	if req.Flavor == "" && req.OnIdle == "" && req.IdleTimeoutMinutes == nil && req.MaxRuntimeMinutes == nil && req.Ports == nil {
		return api.DevPodInfo{}, invalid("provide flavor, on_idle, idle_timeout_minutes, max_runtime_minutes, or ports")
	}
	return m.modifyDevPod(ctx, ns, name, func(d *apps.Deployment) (bool, error) {
		if req.Flavor == "" {
			if _, err := m.authorizeDevPodGroup(ctx, d); err != nil {
				return false, err
			}
		}
		if req.OnIdle != "" || req.IdleTimeoutMinutes != nil || req.MaxRuntimeMinutes != nil {
			info := devInfo(d)
			action, minutes := info.OnIdle, info.IdleTimeoutMinutes
			if req.OnIdle != "" {
				action = req.OnIdle
			}
			if req.IdleTimeoutMinutes != nil {
				minutes = *req.IdleTimeoutMinutes
			}
			// Each limit is resolved only when the caller sets it, so a later platform
			// default change never rewrites a limit the user did not touch.
			settings := m.dataStore.EffectiveSettings(ctx, m.cfg).Server
			var err error
			if req.OnIdle != "" || req.IdleTimeoutMinutes != nil {
				if minutes, err = idleMinutes(settings, action, minutes); err != nil {
					return false, err
				}
			}
			runtime := info.MaxRuntimeMinutes
			if req.MaxRuntimeMinutes != nil {
				if runtime, err = runtimeMinutes(settings, *req.MaxRuntimeMinutes); err != nil {
					return false, err
				}
			}
			if d.Annotations == nil {
				d.Annotations = map[string]string{}
			}
			d.Annotations[idleAction], d.Annotations[idleTimeout], d.Annotations[maxRuntime] = action, strconv.Itoa(minutes), strconv.Itoa(runtime)
			// A running DevPod that receives a limit needs a runtime clock.
			if _, clocked := d.Annotations[startedAt]; !clocked && runtime > 0 && devStopReason(d) == "" {
				d.Annotations[startedAt] = time.Now().UTC().Format(time.RFC3339Nano)
			}
			// Enabling a reaping policy starts a fresh idle window.
			if action != api.DevPodIdleOff && info.OnIdle != action {
				touchDevPod(d, time.Now())
			}
		}
		if req.Ports != nil {
			// Only the annotation moves, so a running DevPod keeps its pod and processes;
			// the proxy and port-forward whitelist pick the new list up on the next read.
			ports, err := validDevPodPorts(*req.Ports)
			if err != nil {
				return false, err
			}
			if d.Annotations == nil {
				d.Annotations = map[string]string{}
			}
			d.Annotations[devPorts] = encodeDevPodPorts(ports)
		}
		if req.Flavor == "" {
			return true, nil
		}
		if err := m.resizeDevPod(ctx, d, req.Flavor); err != nil {
			return false, err
		}
		return true, nil
	})
}

func (m *DevPods) resizeDevPod(ctx context.Context, d *apps.Deployment, flavor string) error {
	g, err := m.checkDevPodBilling(ctx, d, true)
	if err != nil {
		return err
	}
	if err := archivedGroup(g); err != nil {
		return err
	}
	catalog, err := store.ResolveCatalog(ctx, m.dataStore, m.cfg)
	if err != nil {
		return err
	}
	f, err := resolveFlavor(ctx, catalog.Flavors, flavor, api.KindDevPod)
	if err != nil {
		return err
	}
	spec := &d.Spec.Template.Spec
	if len(spec.Containers) == 0 || len(spec.Containers) > 1 && spec.Containers[0].Name != containerName {
		return api.Error{Code: "NOT_READY", Message: "DevPod has no workload container"}
	}
	// A flavor change re-checks the limits the DevPod already carries: a smaller flavor cannot
	// host the shm or scratch size the DevPod was created with.
	limits := m.dataStore.EffectiveSettings(ctx, m.cfg).Server
	for _, volume := range spec.Volumes {
		if volume.EmptyDir == nil || volume.EmptyDir.SizeLimit == nil {
			continue
		}
		switch volume.Name {
		case "shm":
			if err := exceedsCaps("shm", *volume.EmptyDir.SizeLimit, []string{f.Memory, f.MaxSHMSize, limits.MaxSHMSize}); err != nil {
				return err
			}
		case "scratch":
			if err := exceedsCaps("scratch", *volume.EmptyDir.SizeLimit, []string{f.MaxScratchSize, limits.MaxScratchSize}); err != nil {
				return err
			}
		}
	}
	resized := m.jobs.podTemplate(api.SubmitJobRequest{}, f, "", gitInputs{}, nil).Spec
	spec.Containers[0].Resources = resized.Containers[0].Resources
	spec.NodeSelector = resized.NodeSelector
	spec.Tolerations = resized.Tolerations
	spec.RuntimeClassName = resized.RuntimeClassName
	d.Labels[flavorLabel] = f.Name
	if d.Spec.Template.Labels == nil {
		d.Spec.Template.Labels = map[string]string{}
	}
	d.Spec.Template.Labels[flavorLabel] = f.Name
	if rates := rateAnnotations(catalog.Version, f, m.cfg.Billing.CardMemoryMiB); rates != nil {
		if d.Spec.Template.Annotations == nil {
			d.Spec.Template.Annotations = map[string]string{}
		}
		if d.Annotations == nil {
			d.Annotations = map[string]string{}
		}
		maps.Copy(d.Spec.Template.Annotations, rates)
		maps.Copy(d.Annotations, rates)
	}
	// A resize rewrites the pod template, so restate the effective whitelist on the
	// annotation every read uses: a deployment that only declared ports on the template
	// converges here, and the two can never drift apart.
	if d.Annotations == nil {
		d.Annotations = map[string]string{}
	}
	d.Annotations[devPorts] = encodeDevPodPorts(devInfo(d).Ports)
	if devStopReason(d) == "" {
		touchDevPod(d, time.Now())
	}
	return nil
}

func (m *DevPods) modifyDevPod(ctx context.Context, ns, name string, change func(*apps.Deployment) (bool, error)) (api.DevPodInfo, error) {
	d, err := m.devDeployment(ctx, ns, name)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	d, err = m.changeDevPod(ctx, d, change)
	if err != nil {
		return api.DevPodInfo{}, err
	}
	return devInfo(d), nil
}
