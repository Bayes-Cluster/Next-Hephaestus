package k8s

import (
	"context"
	"maps"
	"strconv"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	apps "k8s.io/api/apps/v1"
)

func (m *DevPods) checkDevPodBilling(ctx context.Context, d *apps.Deployment, resize bool) error {
	hold := api.Error{Code: "BILLING_HOLD", Message: "DevPod is on billing hold. Restore your prepaid balance to resume."}
	if devStopReason(d) == stopBilling {
		return hold
	}
	if m.cfg.Billing.Mode != "prepaid" {
		return nil
	}
	t := config.Governance(ctx)
	if m.dataStore != nil {
		var err error
		t, err = m.dataStore.TenantByNamespace(ctx, d.Namespace)
		if err != nil {
			return err
		}
	}
	if t.BillingState == "suspended" {
		return hold
	}
	if resize && t.BalanceMicros < 0 {
		return api.Error{Code: "INSUFFICIENT_BALANCE", Message: "Restore your prepaid balance before resizing this DevPod."}
	}
	return nil
}

func (m *DevPods) StopDevPod(ctx context.Context, ns, name string) (api.DevPodInfo, error) {
	return m.modifyDevPod(ctx, ns, name, func(d *apps.Deployment) (bool, error) {
		if devStopReason(d) == stopBilling {
			return false, nil
		}
		setDevStopReason(d, stopManual)
		return true, nil
	})
}

func (m *DevPods) StartDevPod(ctx context.Context, ns, name string) (api.DevPodInfo, error) {
	return m.modifyDevPod(ctx, ns, name, func(d *apps.Deployment) (bool, error) {
		if err := m.checkDevPodBilling(ctx, d, false); err != nil {
			return false, err
		}
		setDevStopReason(d, "")
		touchDevPod(d, time.Now())
		return true, nil
	})
}

func (m *DevPods) ResizeDevPod(ctx context.Context, ns, name, flavor string) (api.DevPodInfo, error) {
	if flavor == "" {
		return api.DevPodInfo{}, invalid("flavor is required")
	}
	return m.UpdateDevPod(ctx, ns, name, api.UpdateDevPodRequest{Flavor: flavor})
}

func (m *DevPods) UpdateDevPod(ctx context.Context, ns, name string, req api.UpdateDevPodRequest) (api.DevPodInfo, error) {
	if req.Flavor == "" && req.OnIdle == "" && req.IdleTimeoutMinutes == nil {
		return api.DevPodInfo{}, invalid("provide flavor, on_idle, or idle_timeout_minutes")
	}
	return m.modifyDevPod(ctx, ns, name, func(d *apps.Deployment) (bool, error) {
		if req.OnIdle != "" || req.IdleTimeoutMinutes != nil {
			info := devInfo(d)
			action, minutes := info.OnIdle, info.IdleTimeoutMinutes
			if req.OnIdle != "" {
				action = req.OnIdle
			}
			if req.IdleTimeoutMinutes != nil {
				minutes = *req.IdleTimeoutMinutes
			}
			minutes, err := idleMinutes(m.dataStore.EffectiveSettings(ctx, m.cfg).Server, action, minutes)
			if err != nil {
				return false, err
			}
			if d.Annotations == nil {
				d.Annotations = map[string]string{}
			}
			d.Annotations[idleAction], d.Annotations[idleTimeout] = action, strconv.Itoa(minutes)
			if action == api.DevPodIdleStop && info.OnIdle != action {
				touchDevPod(d, time.Now())
			}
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
	if err := m.checkDevPodBilling(ctx, d, true); err != nil {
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
	resized := m.jobs.podTemplate(api.SubmitJobRequest{}, f, "", "", false, nil).Spec
	spec.Containers[0].Resources = resized.Containers[0].Resources
	spec.NodeSelector = resized.NodeSelector
	spec.Tolerations = resized.Tolerations
	spec.RuntimeClassName = resized.RuntimeClassName
	d.Labels[flavorLabel], d.Labels[queueLabel] = f.Name, f.LocalQueue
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
