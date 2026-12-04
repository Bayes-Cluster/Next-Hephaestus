# Artifact creation contract for #164

`POST /api/v1/artifacts` accepts `name`, `type` (`dataset` or `model`),
and optional `group_id`. Omit `group_id` to create a personal artifact.
To create a group artifact, send the ID of a group the caller belongs to.
The response identifies the owner as `group/<group_id>`. After publication
and copying, group workloads can bind the version read-only using
`artifact:group/<group_id>/<name>@v1:/path`.

The existing import request uses `group` to select the billing and queue group.
