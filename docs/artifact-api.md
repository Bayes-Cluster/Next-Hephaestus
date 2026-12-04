# Artifact API

All endpoints return JSON and use the standard API error envelope.

| Method | Path | Request | Successful response |
| --- | --- | --- | --- |
| GET | `/api/v1/artifacts` | Query parameters, see below | 200 with one page of artifacts |
| POST | `/api/v1/artifacts` | `CreateArtifactRequest` | 201 with the artifact |
| GET | `/api/v1/artifacts/{id}` | None | 200 with one artifact |
| PATCH | `/api/v1/artifacts/{id}` | `ArtifactPatch` | 200 with the updated artifact |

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
`DataBinding` such as `artifact:<owner>/<name>@vN` take as before.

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
