# Argo Workflow Pod cleanup

The Argo Workflows 3.7 controller is installed separately from the Hephaestus
overlays. For a stock installation with an empty
`argo/workflow-controller-configmap`, apply the cleanup settings after installing
Argo:

```sh
kubectl apply -k deploy/base/argo-workflows
```

For an existing controller configuration, merge the provided
`workflowDefaults.spec.podGC` values into the ConfigMap the controller reads.
Preserve other settings and workflow defaults. If the ConfigMap uses a
`data.config` YAML document, merge the values inside that document. For a
Helm-managed controller, make the change in its Helm values.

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

1. Run `kubectl kustomize deploy/base/argo-workflows` and check that the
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
