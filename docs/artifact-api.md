# Artifact API

All endpoints return JSON and use the standard API error envelope.

| Method | Path | Request | Successful response |
| --- | --- | --- | --- |
| GET | `/api/v1/artifacts` | Query parameters, see below | 200 with one page of artifacts |
| POST | `/api/v1/artifacts` | `CreateArtifactRequest` | 201 with the artifact |
| GET | `/api/v1/artifacts/{id}` | None | 200 with one artifact |
| PATCH | `/api/v1/artifacts/{id}` | `ArtifactPatch` | 200 with the updated artifact |
| POST | `/api/v1/job-history/{uid}/artifact` | `SaveJobArtifactRequest`, see below | 202 with the import |

## Creation (#164)

`POST /api/v1/artifacts` accepts `name`, `type` (`dataset` or `model`),
and optional `group_id`. Omit `group_id` to create a personal artifact.
To create a group artifact, send the ID of a group the caller belongs to.
The response identifies the owner as `group/<group_id>`. After publication
and copying, group workloads can bind the version read-only using
`artifact:group/<group_id>/<name>@v1:/path`.

The existing import request uses `group` to select the billing and queue group.

## Description and tags (#61)

Every artifact carries a `description` and `tags`. Send both at creation, or
change either one with `PATCH /api/v1/artifacts/{id}`, which only the artifact's
creator may call. An omitted field keeps its value and `"tags": []` removes
every tag.

| Field | Rule |
| --- | --- |
| `description` | Plain text, at most 1024 characters. Line breaks and tabs are kept. |
| `tags` | At most 20 RFC 1123 labels such as `llm` or `computer-vision`. Tags are trimmed, lowercased, sorted and deduplicated. |

Invalid metadata returns 400 with `INVALID_ARGUMENT`, as it does for an
unknown field. Metadata changes do not touch versions or publication.

## Listing

A page holds one row per artifact, with the versions the caller may act on:

```json
{"artifacts":[{"id":"…","owner":"alice","owned":true,"name":"training","type":"dataset","description":"…","tags":["nlp"],"versions":[{"id":"…","artifact_id":"…","owner":"alice","name":"training","type":"dataset","version":1,"status":"private"}]}],"total":42}
```

Each version keeps its `version` and `status`, which publish, import and a
`DataBinding` such as `artifact:<owner>/<name>@vN` take as before. A version
that a saved job fills also reports its `import`, see below.

| Query | Effect |
| --- | --- |
| `type` | `dataset` or `model` |
| `q` | Text contained in the name, ignoring case. `%` and `_` are literal. |
| `tag` | Artifacts carrying exactly this tag, ignoring case. |
| `visibility` | `private` (your personal artifacts without an approved version), `group` (owned by the group the listing acts under) or `public` (has an approved version). Omit for all three. |
| `limit`, `offset` | Page size from 1 to 500, 50 by default, and the artifacts to skip. |
| `group` | The group the listing acts under. Defaults to the caller's default group. |

The listing acts under one group. It holds the caller's personal artifacts,
the artifacts that group owns and public artifacts, which are personal
artifacts with an approved version. An artifact of another group the caller
belongs to is listed only when that group is named. `GET /api/v1/artifacts/{id}`
is not bound to a group: it returns any artifact the caller may read.

The server first narrows the rows to what the caller may see under the group.
Only then does it filter, search, count and page, so a hidden artifact matches
no search and moves no page. The datasets configured for the group come first
as public artifacts with IDs `static-<name>`; they carry no tags and answer `q`
but not `tag`.

The creator sees every version of an artifact. Everyone else sees its approved
versions only.

## Saving a job's run directory (#59)

`POST /api/v1/job-history/{uid}/artifact?group=<group-id>` stores the run
directory that a finished job retained (`/heph-run`, which is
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
- `description` and `tags` follow the rules above and are stored when the
  save creates the artifact. An existing artifact keeps its metadata.

The response is `202 Accepted`. The named Job appears within one transfer
reconciler tick:

```json
{"job": "artifact-import-<version-id>", "version": {"id": "<version-id>", "owner": "alice", "name": "weights", "type": "model", "version": 3, "status": "private", "import": {"status": "importing", "job_uid": "<uid>"}}}
```

Every artifact listing reports the same `import` object. Its status is
`awaiting_upload` while a browser upload has started but not been confirmed
(a fresh upload supersedes it, which is what cancel means on the server),
`importing` once the confirmed archive's import Job runs, then `imported`,
or `failed` with `error` set to the error the transfer helper reported, or to
the Job's reason when the helper did not, such as a deadline. Repeated
archive failures pause the import as `recovery_paused` until the owner calls
`POST /api/v1/artifacts/{id}/retry-recovery`. A version whose import has not
succeeded cannot be published, and an artifact with an awaiting, importing or
paused import cannot be deleted.

A saved version takes no other import. `POST /api/v1/artifacts/{id}/import`
answers `409 CONFLICT` for it, and an import whose transfer Job another import
holds ends as `failed` instead of adopting that Job's result.

A job that has not finished answers `409 CONFLICT`. A job without a retained
run directory, a job of another tenant, or a missing workspace claim answers
`404 NOT_FOUND`.
