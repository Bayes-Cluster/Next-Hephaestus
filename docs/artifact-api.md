# Artifact creation contract for #164

`POST /api/v1/artifacts` accepts `name`, `type` (`dataset` or `model`),
and optional `group_id`. Omit `group_id` to create a personal artifact.
To create a group artifact, send the ID of a group the caller belongs to.
The response identifies the owner as `group/<group_id>`. After publication
and copying, group workloads can bind the version read-only using
`artifact:group/<group_id>/<name>@v1:/path`.

The existing import request uses `group` to select the billing and queue group.

# Saving a job's run directory for #59

`POST /api/v1/job-history/{uid}/artifact?group=<group-id>` stores the run
directory that a finished Job or JobSet retained (`/heph-run`, which is
`runs/<job>/<id>` on the workspace claim) as the next version of an artifact:

```json
{"name": "weights", "type": "model", "group_id": "lab", "idempotency_key": "6f1a0c2e"}
```

- `group` names the group the job ran under and defaults to the caller's
  default group. The transfer is charged to it, and `group_id` may only repeat
  it, which makes the artifact group-owned.
- The caller's tenant must own the artifact, or no artifact of that name may
  exist for its owner yet. Another tenant's artifact answers `403 FORBIDDEN`.
- `idempotency_key` is 1 to 128 letters, digits or `-_.:`. A retry or a
  concurrent duplicate returns the version the first request stored. A key
  reused for another job or artifact answers `409 CONFLICT`.

The response is `202 Accepted`. The named Job appears within one transfer
reconciler tick:

```json
{"job": "artifact-import-<version-id>", "version": {"id": "<version-id>", "owner": "alice", "name": "weights", "type": "model", "version": 3, "status": "private", "import": {"status": "importing", "job_uid": "<uid>"}}}
```

Every artifact listing reports the same `import` object. Its status is
`importing` until the Job ends, then `imported`, or `failed` with `error` set
to the error the transfer helper reported, or to the Job's reason when the
helper did not, such as a deadline. A version whose import has not succeeded
cannot be published, and an artifact with an import in progress cannot be
deleted.

A saved version takes no other import. `POST /api/v1/artifacts/{id}/import`
answers `409 CONFLICT` for it, and an import whose transfer Job another import
holds ends as `failed` instead of adopting that Job's result.

A job that has not finished answers `409 CONFLICT`. A job without a retained
run directory, a job of another tenant, or a missing workspace claim answers
`404 NOT_FOUND`.
