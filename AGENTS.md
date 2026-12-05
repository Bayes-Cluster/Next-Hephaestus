# Repository Guidelines

## Project Structure

- `cmd/server/` contains the Go control plane entry point and `cmd/heph/` contains the CLI. Shared request and response types live in `pkg/api/`.
- `internal/` holds implementation packages, including HTTP handlers in `internal/server/`, Kubernetes workload management in `internal/k8s/`, MCP in `internal/mcp/`, and persistence in `internal/store/`.
- `web/src/` contains the React and TypeScript dashboard, organized into pages, components, and shared libraries. The Go server embeds the built assets from `web/dist/`.
- `charts/next-hephaestus/` contains the Helm chart for cluster deployment. `configs/server.example.yaml` documents server configuration, and `docs/` holds architecture and operations guides plus assets in `docs/assets/`.

## Build and Develop

Use Go 1.24 or newer and Node.js 22, matching the Go module baseline and CI's Node version.

- `make build` builds the dashboard and both binaries in `bin/`. Use `make build-heph` for the CLI alone.
- `npm --prefix web ci` installs locked dependencies. `npm --prefix web run dev` starts Vite and proxies API and auth requests to `127.0.0.1:8080` by default. Set `HEPH_WEB_BACKEND` to use a different endpoint.
- `./bin/hephaestus-server -config server.local.yaml -kubeconfig /path/to/kubeconfig` runs the built server against a development cluster. Adapt the example configuration and keep credentials in local configuration or environment variables.

## Coding Style

Use `gofmt` for Go, including tab indentation, and run `make vet` for static checks. Match the frontend's two-space indentation, kebab-case filenames such as `platform-settings.tsx`, and PascalCase React component names.

## Web UI Design System

All changes under `web/src/` **must** follow [`docs/design-system.md`](docs/design-system.md) and match the visual density, layout, and component conventions shown in [`docs/template/`](docs/template/README.md):

- Use `web/src/lib/format.ts` for all bytes, memory, CPU, VRAM, durations, timestamps, and credits — never render raw Kubernetes quantities (`Ki`, `m`), raw byte counts, or `micros`.
- Never use raw HTML `<select>`, `<input>`, `<textarea>`, `<button>`, `<progress>`, `<details>`, or `window.confirm()`; always use `components/ui/*` and shared primitives (`DataTable`, `DetailSheet`, `ConfirmDialog`, `ErrorAlert`).
- Keep toolbars to at most 2 rows, table rows to at most 1 primary action + `DropdownMenu`, and always open item details in a right-side `DetailSheet` rather than inline below a table.

## Testing

Put Go `Test…` functions in adjacent `*_test.go` files. Run `make test` for race-enabled tests or `go test ./internal/server` for a focused run. Put UI tests in `web/src/` as `*.test.tsx` and run `npm --prefix web test` for Vitest with jsdom and React Testing Library. CI also builds both layers and checks the Helm chart with `helm lint` and `helm template` over the default, scenario and check values files. CI sets no numeric coverage threshold.

## Commits and Pull Requests

Follow recent imperative commit subjects with an optional scope, such as `feat(web): add admin platform settings`. In PRs, summarize the change, report validation commands and results, link relevant issues, and include screenshots for visible dashboard changes.

## 注意

1. 不保留向后兼容：过时东西直接删，别写迁移脚本和回退方案。
2. 极简主义：选满足当前需求的最简实现，绝不搞“预防性抽象”; UI 避免不必要的次要标签、说明文字、辅助文案、喵属性文字、和荣誉的微文案。 让视觉、布局、间距和清晰的主操作自己完成解释
3. 别造轮子：优先用成熟的、有人维护的第三方库。
4. 添加依赖前先查看项目中已有的依赖。
5. 架构要有远见：绝不接受“先凑合，以后再说”的临时屎山; 开发功能后, 做最小化测试, 而非全量测试
6. 抄作业：先看成熟产品怎么解决，用验证过的模式，别从零发明。
