# Argo Workflow Pod cleanup

The dev-k3s-cpu and prod-k8s-hami overlays render
`argo/workflow-controller-configmap` for the separately installed Argo
Workflows 3.7 controller. Install Argo before applying the overlay. For a
custom namespace, ConfigMap name, or Helm-managed controller, put the same
`workflowDefaults.spec.podGC` values in the configuration that controller
reads. If the existing ConfigMap uses a `data.config` YAML document, merge
the default into that document and omit the overlay ConfigMap. Preserve
existing controller settings and any other workflow defaults.

Argo applies `OnWorkflowCompletion` to Workflows that do not override Pod GC.
It queues completed Pods from successful, failed, and errored runs when the
Workflow finishes and waits `1h` before deleting them. With
`OnPodCompletion`, an early step's log window could expire during a long
Workflow. The renderer sets `archiveLogs: false`, and the Hephaestus log
endpoint streams from Kubernetes Pods. Logs remain accessible while those
Pods and their logs exist, normally through the run and for an hour after
completion. Pod eviction, manual deletion, and log rotation can shorten
availability. Once Pods are reclaimed, the Workflow resource still supplies
the terminal phase, finish time, and node status.

## Deployment smoke check

1. Run `kubectl kustomize deploy/overlays/<overlay>` and check that the
   controller ConfigMap contains `OnWorkflowCompletion` with
   `deleteDelayDuration: 1h`. Confirm the running controller reads that
   ConfigMap and watches tenant namespaces.
2. Submit two pipelines through `heph workflow submit` in a test tenant.
   Have one print a marker and succeed, and the other print a marker and
   exit nonzero. For each Workflow, verify the reconciled policy with
   `kubectl -n "$ns" get workflow "$name" -o jsonpath='{.spec.podGC}'`.
   Confirm the terminal phase with `heph workflow get "$name"` and read
   the marker with `heph workflow logs "$name"`.
3. After the hour and controller reconciliation, check that
   `kubectl -n "$ns" get pods -l "workflows.argoproj.io/workflow=$name"`
   returns no Pods for either run. Check that `heph workflow get "$name"`
   still shows the same terminal phase and node results.
