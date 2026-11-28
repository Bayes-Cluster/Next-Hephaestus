package tenant

import (
	"context"
	"fmt"
	"slices"

	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

const WorkflowExecutor = "next-hephaestus-workflow-executor"

func (r *Reconciler) EnsureWorkflowExecutor(ctx context.Context, ns string) error {
	metadata := meta.ObjectMeta{Name: WorkflowExecutor, Namespace: ns}
	sa, err := ensure(ctx, r.client.CoreV1().ServiceAccounts(ns), WorkflowExecutor, &core.ServiceAccount{
		ObjectMeta: metadata, AutomountServiceAccountToken: ptr.To(false),
	})
	if err != nil {
		return err
	}
	if sa.DeletionTimestamp != nil || ptr.Deref(sa.AutomountServiceAccountToken, true) {
		return fmt.Errorf("workflow executor service account is unavailable")
	}
	want := &rbac.RoleBinding{ObjectMeta: metadata,
		RoleRef:  rbac.RoleRef{APIGroup: rbac.GroupName, Kind: "ClusterRole", Name: WorkflowExecutor},
		Subjects: []rbac.Subject{{Kind: "ServiceAccount", Name: WorkflowExecutor, Namespace: ns}},
	}
	binding, err := ensure(ctx, r.client.RbacV1().RoleBindings(ns), WorkflowExecutor, want)
	if err != nil {
		return err
	}
	if binding.DeletionTimestamp != nil || binding.RoleRef != want.RoleRef || !slices.Equal(binding.Subjects, want.Subjects) {
		return fmt.Errorf("workflow executor role binding does not match configuration")
	}
	return nil
}
