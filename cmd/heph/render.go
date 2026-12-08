package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	"k8s.io/apimachinery/pkg/api/resource"
)

func jsonEnabled(cmd *cobra.Command) bool {
	enabled, _ := cmd.Flags().GetBool("json")
	return enabled
}

func printOutput(cmd *cobra.Command, value any) error {
	if jsonEnabled(cmd) {
		return printJSON(cmd.OutOrStdout(), value)
	}
	return newTerminalRenderer(cmd.OutOrStdout(), time.Now()).write(value)
}

func printStatus(cmd *cobra.Command, message string, value map[string]string) error {
	if jsonEnabled(cmd) {
		return printJSON(cmd.OutOrStdout(), value)
	}
	_, err := fmt.Fprintln(cmd.OutOrStdout(), terminalText(message))
	return err
}

func printDeletion(cmd *cobra.Command, key, value string, err error) error {
	if err != nil {
		return err
	}
	return printStatus(cmd, "Deleted "+value+".", map[string]string{key: value, "status": "deleted"})
}

type terminalRenderer struct {
	out    io.Writer
	styles *lipgloss.Renderer
	color  bool
	now    time.Time
}

func newTerminalRenderer(out io.Writer, now time.Time) terminalRenderer {
	_, noColor := os.LookupEnv("NO_COLOR")
	return terminalRenderer{out: out, styles: lipgloss.NewRenderer(out),
		color: isTerminal(out) && !noColor, now: now}
}

func isTerminal(stream any) bool {
	file, ok := stream.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

func (r terminalRenderer) write(value any) error {
	var output string
	switch v := value.(type) {
	case []api.FlavorInfo:
		output = r.list([]string{"Name", "CPU", "Memory", "GPU", "Rate/hr", "~rate/month", "Kinds"}, "flavors", -1, rowsFor(v, flavorRow))
	case []api.ImageInfo:
		output = r.list([]string{"Name", "Image", "Ports", "Description"}, "images", -1, rowsFor(v, func(i api.ImageInfo) []string {
			return []string{i.Name, i.Image, ports(i.DefaultPorts), i.Description}
		}))
	case []api.DatasetInfo:
		output = r.list([]string{"Name", "Mount Path", "Description"}, "datasets", -1, rowsFor(v, func(d api.DatasetInfo) []string {
			return []string{d.Name, d.MountPath, d.Description}
		}))
	case []api.APIToken:
		output = r.list([]string{"ID", "Name", "Scopes", "Expires"}, "tokens", -1, rowsFor(v, func(t api.APIToken) []string {
			return []string{t.ID, t.Name, strings.Join(t.Scope, ", "), t.ExpiresAt.Format(time.RFC3339)}
		}))
	case []api.GroupMembership:
		output = r.list([]string{"Name", "Role", "Default"}, "groups", -1, rowsFor(v, func(g api.GroupMembership) []string {
			if g.Default {
				return []string{g.ID, g.Role, "default"}
			}
			return []string{g.ID, g.Role, ""}
		}))
	case api.Group:
		output = r.list([]string{"Member", "Role"}, "group "+v.ID, -1, rowsFor(v.Members, func(m api.GroupMember) []string {
			return []string{m.Username, m.Role}
		}))
	case []config.StorageClass:
		output = r.list([]string{"Name", "Expansion", "Default", "Description"}, "storage classes", -1, rowsFor(v, func(c config.StorageClass) []string {
			defaultMark := ""
			if c.Default {
				defaultMark = "default"
			}
			return []string{c.Name, yesNo(c.AllowExpansion), defaultMark, c.Description}
		}))
	case []api.JobInfo:
		output = r.list([]string{"Name", "Kind", "Flavor", "Status", "Pods", "Age"}, "jobs", 3, rowsFor(v, func(j api.JobInfo) []string {
			return []string{j.Name, j.Kind, j.Flavor, j.Status, strconv.Itoa(len(j.Pods)), r.optionalAge(j.CreatedAt)}
		}))
	case []api.DevPodInfo:
		output = r.list([]string{"Name", "Flavor", "Image", "Status", "Idle", "Stop Reason", "Ports", "Age"}, "DevPods", 3, rowsFor(v, func(d api.DevPodInfo) []string {
			return []string{d.Name, d.Flavor, d.Image, d.Status, idlePolicy(d), d.StopReason, ports(d.Ports), r.age(d.CreatedAt)}
		}))
	case userConfig:
		var rows [][]string
		for _, key := range userConfigKeys {
			if val, ok := v[key]; ok {
				rows = append(rows, []string{key, val})
			}
		}
		if len(rows) == 0 {
			for _, key := range userConfigKeys {
				rows = append(rows, []string{key, ""})
			}
		}
		output = r.list([]string{"Key", "Value"}, "defaults", -1, rows)
	case []skillResult:
		output = r.list([]string{"Agent", "Path", "Action"}, "skills", -1, rowsFor(v, func(item skillResult) []string {
			return []string{item.Agent, item.Path, item.Action}
		}))
	case []api.VolumeInfo:
		output = r.list([]string{"Name", "StorageClass", "Access", "Size", "Phase", "Mounted By"}, "volumes", 4, rowsFor(v, volumeRow))
	case api.ArtifactPage:
		rows := rowsFor(v.Artifacts, func(a api.Artifact) []string {
			versions := make([]string, 0, len(a.Versions))
			for _, version := range a.Versions {
				versions = append(versions, fmt.Sprintf("v%d %s", version.Version, versionState(version)))
			}
			return []string{a.Owner + "/" + a.Name, a.Type, strings.Join(versions, ", "), strings.Join(a.Tags, ", "), a.ID}
		})
		output = fmt.Sprintf("Artifacts (%d total)\n", v.Total) + r.list([]string{"Artifact", "Type", "Versions", "Tags", "ID"}, "artifacts", -1, rows)
	case []api.SecretInfo:
		output = r.list([]string{"Name", "Keys", "Updated"}, "secrets", -1, rowsFor(v, func(s api.SecretInfo) []string {
			return []string{s.Name, strings.Join(s.Keys, ", "), r.age(s.UpdatedAt)}
		}))
	case api.DataListing:
		rows := rowsFor(v.Prefixes, func(p string) []string { return []string{"Directory", p} })
		rows = append(rows, rowsFor(v.Objects, func(o api.DataObject) []string { return []string{humanBytes(o.Size), o.Path} })...)
		output = r.list([]string{"Type/Size", "Path"}, "objects or prefixes", -1, rows)
	case api.DataUsage:
		output = fmt.Sprintf("%s across %d objects", humanBytes(v.TotalBytes), v.ObjectCount)
	case []api.DataExport:
		output = r.list([]string{"ID", "Source", "Destination", "Status", "Updated"}, "exports", 3, rowsFor(v, func(e api.DataExport) []string {
			return []string{e.ID, exportSource(e), e.Destination, e.Status, r.age(e.UpdatedAt)}
		}))
	case []api.StorageSource:
		output = r.list([]string{"Name", "Endpoint", "Bucket", "Prefix", "Secret"}, "storage sources", -1, rowsFor(v, sourceRow))
	case []api.WorkflowInfo:
		output = r.list([]string{"Name", "Status", "Nodes", "Age"}, "workflows", 1, rowsFor(v, func(w api.WorkflowInfo) []string {
			return []string{w.Name, w.Status, strconv.Itoa(len(w.Nodes)), r.age(w.CreatedAt)}
		}))
	case []api.PlatformEvent:
		output = r.list([]string{"ID", "Event", "Resource", "Message", "Age"}, "events", -1, rowsFor(v, r.eventRow))
	case api.UserInfo:
		output = r.card("Identity", "User", v.Username, "Tenant/Namespace", v.Namespace, "Role", v.Role,
			"Status", v.Status, "Billing Mode", v.BillingMode)
	case api.BillingSummary:
		output = r.billing(v)
	case api.BillingLedger:
		rows := rowsFor(v.Entries, func(e api.LedgerEntry) []string {
			return []string{e.CreatedAt.Format(time.RFC3339), e.EntryType, e.TenantID, currency(e.AmountMicros, v.Currency), currency(e.BalanceAfterMicros, v.Currency), e.Note}
		})
		output = fmt.Sprintf("Ledger entries (%d total)\n", v.Total) + r.list([]string{"Time", "Type", "Member", "Amount", "Balance", "Note"}, "ledger entries", -1, rows)
	case api.BillingUsage:
		output = r.list([]string{"Time", "Kind", "Workload", "Flavor", "Cost"}, "usage buckets", -1, rowsFor(v.Buckets, func(b api.UsageBucket) []string {
			return []string{b.BucketStart.Format(time.RFC3339), b.WorkloadKind, b.WorkloadName, b.Flavor, currency(b.CostMicros, v.Currency)}
		}))
	case api.QuotaResponse:
		output = r.quota(v, strconv.FormatInt(v.LocalQueue.AdmittedWorkloads, 10))
	case api.UsageSummary:
		active := fmt.Sprintf("%d jobs, %d devpods, %d workflows", v.ActiveJobs, v.ActiveDevPods, v.ActiveWorkflows)
		output = r.quota(v.Quota, active)
	case statusSummary:
		active := fmt.Sprintf("%d jobs, %d devpods, %d workflows", v.ActiveJobs, v.ActiveDevPods, v.ActiveWorkflows)
		output = r.card("Status", "Group", v.GroupID, "Balance", currency(v.BalanceMicros, v.Currency)) +
			"\n\n" + r.quota(v.Quota, active)
	case api.JobInfo:
		output = r.card("Job", "Name", v.Name, "Kind", v.Kind, "Flavor", v.Flavor, "Queue", v.Queue, "Status", v.Status)
		if a := v.Admission; a != nil {
			output += "\n\n" + r.card("Admission", "Admitted", strconv.FormatBool(a.Admitted),
				"Cluster Queue", a.ClusterQueue, "Reason", a.Reason, "Message", a.Message)
		}
		if len(v.Pods) > 0 {
			rows := rowsFor(v.Pods, func(p api.PodStatusInfo) []string {
				exitCode := "--"
				if p.ExitCode != nil {
					exitCode = strconv.FormatInt(int64(*p.ExitCode), 10)
				}
				return []string{p.Name, p.Replica, p.Phase, exitCode, p.Reason}
			})
			output += "\n\n" + r.heading("Pods") + "\n" + r.list([]string{"Name", "Replica", "Phase", "Exit Code", "Reason"}, "pods", 2, rows)
		}
	case api.DevPodInfo:
		output = r.devPod(v)
	case api.WorkloadMetrics:
		output = r.metrics(v)
	case storage.MetricsPage:
		noun := "point"
		if len(v.Points) != 1 {
			noun += "s"
		}
		output = fmt.Sprintf("Training metrics (%d %s, collection %s)\n", len(v.Points), noun, v.Collection) +
			r.list([]string{"Tag", "Step", "Wall Time", "Value"}, "training metric points", -1, rowsFor(v.Points, func(p storage.TFScalar) []string {
				return []string{p.Tag, strconv.FormatInt(p.Step, 10), r.age(time.Unix(int64(p.WallTime), 0)), strconv.FormatFloat(p.Value, 'g', -1, 64)}
			}))
	case devPodDetails:
		output = r.devPod(v.DevPodInfo) + "\n\n" + r.metrics(v.Metrics)
	case api.VolumeInfo:
		row := volumeRow(v)
		output = r.card("Volume", "Name", row[0], "StorageClass", row[1], "Access", row[2], "Size", row[3], "Phase", row[4], "Mounted By", row[5])
	case api.Artifact:
		fields := []string{"Name", v.Owner + "/" + v.Name, "Type", v.Type, "ID", v.ID, "Description", v.Description, "Tags", strings.Join(v.Tags, ", ")}
		for _, version := range v.Versions {
			fields = append(fields, fmt.Sprintf("v%d", version.Version), versionState(version))
			if version.Import != nil && version.Import.Error != "" {
				fields = append(fields, fmt.Sprintf("v%d Error", version.Version), version.Import.Error)
			}
		}
		output = r.card("Artifact", fields...)
	case api.ArtifactVersion:
		fields := []string{"Name", v.Owner + "/" + v.Name, "Type", v.Type,
			"Version", fmt.Sprintf("v%d", v.Version), "Status", v.Status, "ID", v.ID}
		if v.Import != nil {
			fields = append(fields, "Import", v.Import.Status)
			if v.Import.Error != "" {
				fields = append(fields, "Error", v.Import.Error)
			}
		}
		output = r.card("Artifact Version", fields...)
	case api.ArtifactImport:
		fields := []string{"Name", v.Version.Owner + "/" + v.Version.Name,
			"Version", fmt.Sprintf("v%d", v.Version.Version), "Artifact ID", v.Version.ArtifactID, "Job", v.Job}
		if v.Version.Import != nil {
			fields = append(fields, "Import", v.Version.Import.Status)
			if v.Version.Import.Error != "" {
				fields = append(fields, "Error", v.Version.Import.Error)
			}
		}
		output = r.card("Artifact Import", fields...)
	case api.SecretInfo:
		output = r.card("Secret", "Name", v.Name, "Keys", strings.Join(v.Keys, ", "), "Updated", r.age(v.UpdatedAt))
	case api.DataExport:
		output = r.card("Export", "ID", v.ID, "Source", exportSource(v), "Destination", v.Destination, "Status", v.Status, "Error", v.ErrorMessage)
	case api.StorageSource:
		output = r.card("Storage source", "Name", v.Name, "Endpoint", v.Endpoint, "Bucket", v.Bucket, "Prefix", v.Prefix, "Secret", v.SecretName)
	case api.WorkflowInfo:
		output = r.workflow(v)
	default:
		return fmt.Errorf("no terminal renderer for %T", value)
	}
	_, err := fmt.Fprintln(r.out, output)
	return err
}

func idlePolicy(d api.DevPodInfo) string {
	action := d.OnIdle
	if action == "" {
		action = api.DevPodIdleStop
	}
	if action == api.DevPodIdleOff || d.IdleTimeoutMinutes <= 0 {
		return action
	}
	return fmt.Sprintf("%s %dm", action, d.IdleTimeoutMinutes)
}

func runtimeLimit(minutes int) string {
	if minutes < 0 {
		return "off"
	}
	if minutes == 0 {
		return ""
	}
	return fmt.Sprintf("%dm", minutes)
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

func (r terminalRenderer) devPod(v api.DevPodInfo) string {
	fields := []string{"Name", v.Name, "Flavor", v.Flavor, "Image", v.Image, "Status", v.Status, "Idle", idlePolicy(v),
		"Max Runtime", runtimeLimit(v.MaxRuntimeMinutes),
		"Ports", ports(v.Ports), "Pod", v.PodName, "Last Active", r.age(v.LastActiveAt)}
	if v.StopReason != "" || v.Status == "Stopped" {
		fields = append(fields, "Stop Reason", v.StopReason)
	}
	return r.card("DevPod", fields...)
}

func (r terminalRenderer) metrics(v api.WorkloadMetrics) string {
	return r.heading("Metrics") + "\n" + r.list(
		[]string{"Pod", "Status", "CPU", "Memory", "GPU", "Sampled"}, "metric samples", -1, rowsFor(v.Pods, r.metricsRow))
}

func (r terminalRenderer) metricsRow(pod api.PodMetrics) []string {
	cpu, memory, gpu, sampled := "", "", "", ""
	if sample := pod.Sample; sample != nil {
		cpu = fmt.Sprintf("%gm", sample.CPUMillicores)
		memory = humanBytes(int64(sample.MemoryBytes))
		if sample.GPUUtilizationPercent != nil {
			gpu = fmt.Sprintf("%g%%", *sample.GPUUtilizationPercent)
		}
		sampled = r.age(sample.SampledAt)
	}
	return []string{pod.Pod, pod.Status, cpu, memory, gpu, sampled}
}

func (r terminalRenderer) billing(v api.BillingSummary) string {
	return r.card("Billing", "Group", v.GroupID, "Mode", v.Mode, "State", v.BillingState, "Balance", currency(v.BalanceMicros, v.Currency),
		"Month Spend", currency(v.MonthSpendMicros, v.Currency), "Total Spend", currency(v.TotalSpendMicros, v.Currency)) +
		"\n\n" + r.heading("Breakdown") + "\n" + r.list([]string{"Flavor", "Kind", "CPU (core-h)", "Memory (GiB-h)", "GPU (h)", "Cost"},
		"billing entries", -1, rowsFor(v.Breakdown, func(b api.BillingBreakdown) []string {
			return []string{b.Flavor, b.Kind, fmt.Sprintf("%.2f", b.CPUCoreHours), fmt.Sprintf("%.2f", b.MemoryGiBHours),
				fmt.Sprintf("%.2f", b.GPUHours), currency(b.CostMicros, v.Currency)}
		}))
}

func (r terminalRenderer) quota(v api.QuotaResponse, active string) string {
	queue := v.ClusterQueue
	resources := make(map[string]map[string]struct{})
	for _, metric := range []map[string]map[string]string{queue.NominalQuota, queue.Usage, queue.Reservation} {
		for flavor, values := range metric {
			if resources[flavor] == nil {
				resources[flavor] = make(map[string]struct{})
			}
			for name := range values {
				resources[flavor][name] = struct{}{}
			}
		}
	}
	var rows [][]string
	for _, flavor := range slices.Sorted(maps.Keys(resources)) {
		for _, name := range slices.Sorted(maps.Keys(resources[flavor])) {
			row := []string{flavor, name}
			for _, metric := range []map[string]map[string]string{queue.NominalQuota, queue.Usage, queue.Reservation} {
				value := metric[flavor][name]
				if name == "memory" || name == "ephemeral-storage" {
					value = sizeQuantity(value)
				}
				row = append(row, value)
			}
			rows = append(rows, row)
		}
	}
	return r.card("Quota", "Queue", queue.Name, "Local Queue", v.LocalQueue.Name, "Active Workloads", active,
		"Pending", strconv.FormatInt(v.LocalQueue.PendingWorkloads, 10)) + "\n\n" +
		r.list([]string{"Flavor", "Resource", "Nominal", "Used", "Reserved"}, "quota resources", -1, rows)
}

func (r terminalRenderer) workflow(v api.WorkflowInfo) string {
	return r.card("Workflow", "Name", v.Name, "Status", v.Status, "Age", r.age(v.CreatedAt), "Finished", r.optionalAge(v.FinishedAt)) +
		"\n\n" + r.heading("Nodes") + "\n" + r.list([]string{"Name", "Type", "Status", "Pod", "Message"}, "nodes", 2, rowsFor(v.Nodes, func(n api.WorkflowNode) []string {
		name := n.DisplayName
		if name == "" {
			name = n.Name
		}
		return []string{name, n.Type, n.Phase, n.PodName, n.Message}
	}))
}

func (r terminalRenderer) heading(text string) string {
	if r.color {
		return r.styles.NewStyle().Bold(true).Render(text)
	}
	return text
}

func (r terminalRenderer) badge(text string) string {
	if !r.color {
		return text
	}
	var fg lipgloss.TerminalColor
	switch strings.ToLower(text) {
	case "running", "succeeded", "bound", "normal", "active", "completed":
		fg = lipgloss.Color("2")
	case "queued", "pending", "resizing", "warning", "recovery_paused", "terminating", "importing":
		fg = lipgloss.Color("3")
	case "stopped", "awaiting_upload":
		fg = lipgloss.Color("8")
	case "failed", "error", "suspended", "billing_hold":
		fg = lipgloss.Color("1")
	default:
		return text
	}
	return r.styles.NewStyle().Foreground(fg).Background(lipgloss.Color("236")).Bold(true).Padding(0, 1).Render(text)
}

func (r terminalRenderer) list(headers []string, items string, statusColumn int, rows [][]string) string {
	if len(rows) == 0 {
		msg := "No " + items + " yet."
		hints := map[string]string{
			"jobs":      "Submit one with 'heph run -- <command>'.",
			"DevPods":   "Create one with 'heph dev create <name>'.",
			"volumes":   "Create one with 'heph volume create <name> --size 10Gi'.",
			"secrets":   "Add one with 'heph secret set <name> KEY=VALUE'.",
			"workflows": "Submit one with 'heph workflow submit --manifest <file>'.",
			"groups":    "Ask a platform administrator to add you to one.",
		}
		if hint := hints[items]; hint != "" {
			msg += " " + hint
		}
		if r.color {
			return r.styles.NewStyle().Faint(true).Render(msg)
		}
		return msg
	}
	for _, row := range rows {
		for i, cell := range row {
			row[i] = tableCell(cell)
		}
		if statusColumn >= 0 {
			row[statusColumn] = r.badge(row[statusColumn])
		}
	}
	return r.grid(headers, rows)
}

func (r terminalRenderer) card(title string, fields ...string) string {
	var rows [][]string
	for i := 0; i < len(fields); i += 2 {
		label, value := fields[i], tableCell(fields[i+1])
		switch label {
		case "State", "Phase", "Status", "Import":
			value = r.badge(value)
		}
		rows = append(rows, []string{r.heading(label), value})
	}
	return r.heading(title) + "\n" + r.grid(nil, rows)
}

func (r terminalRenderer) grid(headers []string, rows [][]string) string {
	// Keep BorderHeader enabled so Lip Gloss includes the bottom border on headerless cards.
	return table.New().Headers(headers...).Rows(rows...).Border(lipgloss.NormalBorder()).
		BorderHeader(true).BorderColumn(true).
		StyleFunc(func(row, col int) lipgloss.Style {
			style := r.styles.NewStyle().Padding(0, 1)
			if row == table.HeaderRow && r.color {
				style = style.Bold(true)
			}
			return style
		}).Render()
}

func tableCell(value string) string {
	value = terminalText(value)
	if value == "" {
		return "--"
	}
	return value
}

func (r terminalRenderer) age(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := max(r.now.Sub(t), 0)
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd ago", d/(24*time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh ago", d/time.Hour)
	case d >= time.Minute:
		return fmt.Sprintf("%dm ago", d/time.Minute)
	default:
		return fmt.Sprintf("%ds ago", d/time.Second)
	}
}

func (r terminalRenderer) optionalAge(t *time.Time) string {
	if t == nil {
		return ""
	}
	return r.age(*t)
}

func rowsFor[T any](items []T, row func(T) []string) [][]string {
	rows := make([][]string, 0, len(items))
	for _, item := range items {
		rows = append(rows, row(item))
	}
	return rows
}

// versionState describes a version and, while a saved import has not succeeded, how it goes. The
// import's error is a card field of 'heph artifact get', not a table cell.
func versionState(v api.ArtifactVersion) string {
	if v.Import == nil {
		return v.Status
	}
	return fmt.Sprintf("%s (import %s)", v.Status, v.Import.Status)
}

func flavorRow(f api.FlavorInfo) []string {
	rate, monthly := "", ""
	// The estimate is what the server prices with: a direct rate when the flavor carries one,
	// and the card-rate estimate otherwise. Both columns follow the flavor's currency.
	if f.EstimatedHourlyRateMicros != nil {
		code := f.RateCurrency
		rate = currency(*f.EstimatedHourlyRateMicros, code) + "/hr"
		monthly = currency(*f.EstimatedHourlyRateMicros*730, code) + "/mo"
	}
	return []string{f.Name, f.CPU, sizeQuantity(f.Memory), strconv.Itoa(f.GPU), rate, monthly, strings.Join(f.SupportedKinds, ", ")}
}

func volumeRow(v api.VolumeInfo) []string {
	refs := make([]string, 0, len(v.MountedBy))
	for _, ref := range v.MountedBy {
		refs = append(refs, ref.Kind+"/"+ref.Name)
	}
	return []string{v.Name, v.StorageClass, v.AccessMode, sizeQuantity(v.Size), v.Phase, strings.Join(refs, ", ")}
}

func sourceRow(s api.StorageSource) []string {
	return []string{s.Name, s.Endpoint, s.Bucket, s.Prefix, s.SecretName}
}

func exportSource(e api.DataExport) string {
	if e.SourceType == "workspace" {
		return "workspace:" + e.SourcePath
	}
	return "vol:" + e.SourceName + ":" + e.SourcePath
}

func (r terminalRenderer) eventRow(e api.PlatformEvent) []string {
	resource := strings.Trim(e.ResourceKind+"/"+e.ResourceName, "/")
	message := e.Message
	if message == "" {
		message = e.Title
	}
	return []string{strconv.FormatInt(e.ID, 10), e.Kind, resource, message, r.age(e.CreatedAt)}
}

func ports(values []int) string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, strconv.Itoa(value))
	}
	return strings.Join(result, ", ")
}

func currency(micros int64, code string) string {
	negative := micros < 0
	cents, remainder := micros/10_000, micros%10_000
	if negative {
		cents, remainder = -cents, -remainder
	}
	if remainder >= 5_000 {
		cents++
	}
	if code == "" || code == "USD" {
		code = "$"
	} else {
		code += " "
	}
	if negative && cents != 0 {
		code = "-" + code
	}
	return fmt.Sprintf("%s%d.%02d", code, cents/100, cents%100)
}

func humanBytes(bytes int64) string {
	value := float64(bytes)
	for _, unit := range []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"} {
		if value < 1024 || unit == "EiB" {
			return strings.TrimSuffix(fmt.Sprintf("%.1f", value), ".0") + " " + unit
		}
		value /= 1024
	}
	return ""
}

func sizeQuantity(value string) string {
	q, err := resource.ParseQuantity(value)
	if err != nil {
		return value
	}
	return humanBytes(q.Value())
}

func terminalText(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	return strings.TrimSpace(value)
}
