# Dashboard routing

GitHub #42 adopts React Router 7 in declarative mode. `BrowserRouter` handles
browser history, `NavLink` marks the current workspace or admin entry, and
`useParams` reads workload details. The Vite app and embedded Go server
already serve the dashboard for direct requests to application routes.
React Query continues to own API fetches and caching.

Keeping the hand-written history and hash listeners would avoid a dependency
but require the shell to coordinate matching, active links, history and
detail selection. React Router's data and framework modes would add a second
data lifecycle or build integration. Declarative mode covers the required
URL and navigation behavior with the existing build and API setup.

- Workspace pages share one route list and navigation group. Add Storage &
  Secrets between Workloads and Artifacts in `web/src/app.tsx` when #45 ships.
- Members enter at `/overview` and administrators enter at `/admin/cluster`
  from the root URL. The shell only registers Admin pages for administrators.
- The Workloads page keeps its state in the URL. The path selects the tab
  and opens the drawer, and the query keeps the job filters (`status`,
  `type`), the visited pages and the `uid` and `group` of the open job
  instance. A reload or a shared link restores the page.
- A visited page is one `after` cursor, written beside the `group` it was
  issued for. A cursor only counts while the link names the group the page
  acts under, so an older link with a cursor but no group opens the first
  page instead of reusing the cursor under another group.
- Share job details as `/workloads/jobs/<name>?uid=<uid>&group=<group>`.
  The `uid` opens the same instance when a name is reused. A pinned
  instance is read from history once its object left the cluster or
  another job took its name, together with its archived logs.
- History is kept per group, so the link names the group whose history
  holds the instance. A viewer who belongs to it opens the dashboard under
  that group, as if it were chosen in the switcher, and the history and
  archived log reads use it. Choosing another group on a workload page
  names it in the link instead and closes the detail of the previous
  group. A group the viewer is outside is ignored, so the server's own
  permission checks are unchanged. Without `uid` the name opens the live
  instance. DevPod and workflow details are `/workloads/devpods/<name>`
  and `/workloads/workflows/<name>`.
  Previous hash URLs open the workloads list. The former `/account` page
  has been replaced by `/overview`.
- The sign-in link passes the current URL to the server as `next`.
  The server validates that it is a local path before redirecting after OAuth.

[React Router routing](https://reactrouter.com/start/declarative/routing) ·
[shadcn sidebar-07](https://ui.shadcn.com/blocks/sidebar#sidebar-07) ·
[shadcn dashboard-01](https://ui.shadcn.com/blocks/dashboard#dashboard-01)
