# Runtime settings API

The Web card uses the existing administrator authentication and session
same-origin rules. All three endpoints return JSON and use the standard API
error envelope.

| Method | Path | Request | Successful response |
| --- | --- | --- | --- |
| GET | `/api/v1/admin/settings` | None | 200 with an array of all settings |
| PATCH | `/api/v1/admin/settings/{key}` | `{"value": <typed JSON value>}` | 200 with the updated setting |
| DELETE | `/api/v1/admin/settings/{key}` | None | 200 with the reset setting |

Each setting has the same shape.

```json
{"key":"workload.finished_ttl_seconds","default":86400,"effective":7200,"override":7200}
```

`default` is the startup YAML value, including any built-in default. `override`
is `null` when no readable override is active. The effective value then comes
from YAML. A reset deletes the persisted override. An explicit override equal
to the default is still an override. PATCH requires a non-null value.

| Key | JSON type |
| --- | --- |
| `git.allowed_hosts` | Array of host strings, at least one |
| `git.credential_hosts` | Array of host strings, may be empty |
| `server.max_shm_size` | Storage quantity string, or empty |
| `server.max_scratch_size` | Storage quantity string, or empty |
| `server.max_patch_bytes` | Integer in bytes |
| `server.devpod_idle_timeout_minutes` | Integer in minutes |
| `server.devpod_max_idle_timeout_minutes` | Integer in minutes |
| `server.devpod_max_runtime_minutes` | Integer in minutes |
| `server.devpod_max_runtime_limit_minutes` | Integer in minutes |
| `workload.finished_ttl_seconds` | Integer in seconds |
| `metrics.idle_cpu_threshold` | Number in millicores |
| `metrics.idle_gpu_threshold` | Number in percent |

Validation failures and unknown keys return 400 with `INVALID_ARGUMENT`.
Both changing and resetting an idle timeout bound require the resulting
default timeout to be at least one minute and no greater than the maximum,
which is capped at 525600 minutes. When editing both bounds, submit them
in an order that keeps the intermediate range valid. The DevPod maximum
runtime follows the same rule: the default must not exceed the limit, which is
capped at 525600 minutes. A default of `0` leaves the limit to each DevPod.

Successful mutations are audited with the administrator username, the
setting key as the target, and the new effective value in the detail object.
Actions are `runtime_setting.update` and `runtime_setting.reset`.
Consumers read changes during their normal operations. In particular,
workload rendering and DevPod idle policy and runtime limit writes capture
values in the resources they create or update, and the reaper uses current metrics
thresholds each pass.
