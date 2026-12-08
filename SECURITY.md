# Security Policy

## Supported Versions

| Version / branch | Supported |
| --- | --- |
| latest stable `v*` release tag | yes |
| `master` (development) | yes |

Older releases do not receive security fixes; upgrade to the latest stable release.

## Reporting a Vulnerability

Do not open a public GitHub issue for an unpatched vulnerability.

Report it privately through [GitHub Security Advisories](https://github.com/Bayes-Cluster/Next-Hephaestus/security/advisories/new) — "Report a vulnerability" on the repository's Security tab. Private vulnerability reporting is a maintainer-side repository setting; if it is not yet enabled, contact the maintainers to arrange a private disclosure channel.

Include a description, reproduction steps, the affected version or commit, and your assessment of impact.

In scope: control-plane authentication or authorization bypasses, tenant isolation failures, privilege escalation, secret or credential exposure, and injection through workload or API inputs.

## Response Process

- Acknowledgment within about 5 business days.
- The fix is developed privately and shipped in the next release.
- Coordinated disclosure: the advisory is published after the fix is available, with credit to the reporter unless anonymity is requested.
