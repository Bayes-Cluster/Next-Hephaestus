package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/spf13/cobra"
)

// Doctor check statuses. A warning never fails the command; only a fail sets exit code 1.
const (
	doctorOK   = "ok"
	doctorWarn = "warn"
	doctorFail = "fail"
	doctorSkip = "skip"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

type doctorReport struct {
	OK     bool          `json:"ok"`
	Checks []doctorCheck `json:"checks"`
}

func doctorCommand(client func() (*heph.Client, error)) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check server, login, group, billing and Git credential health",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report := runDoctor(cmd, client)
			if err := printDoctor(cmd, report); err != nil {
				return err
			}
			failed := 0
			for _, check := range report.Checks {
				if check.Status == doctorFail {
					failed++
				}
			}
			if failed > 0 {
				return &exitError{code: 1, err: fmt.Errorf("%d of %d checks failed", failed, len(report.Checks))}
			}
			return nil
		},
	}
	cmd.Flags().String("group", "", "diagnose this group instead of the default group")
	return cmd
}

// printDoctor writes the report as JSON under --json and as one line per check otherwise.
func printDoctor(cmd *cobra.Command, report doctorReport) error {
	if jsonEnabled(cmd) {
		return printJSON(cmd.OutOrStdout(), report)
	}
	for _, check := range report.Checks {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%-6s %-4s %s\n", check.Name, check.Status, check.Detail); err != nil {
			return err
		}
	}
	return nil
}

// runDoctor walks the checks in submission order: reach the server, authenticate, resolve a
// chargeable group, read its billing state, then probe the local Git credential. Checks that
// depend on a failed one report skip, except the Git probe, which never needs the server.
func runDoctor(cmd *cobra.Command, client func() (*heph.Client, error)) doctorReport {
	ctx := cmd.Context()
	report := doctorReport{OK: true}
	add := func(name, status, detail string) {
		if status == doctorFail {
			report.OK = false
		}
		report.Checks = append(report.Checks, doctorCheck{Name: name, Status: status, Detail: detail})
	}
	skip := func(name, detail string) { add(name, doctorSkip, detail) }

	c, err := client()
	if err != nil {
		add("health", doctorFail, err.Error())
		skip("auth", "no server connection")
		skip("group", "no server connection")
		skip("quota", "no server connection")
		addGitCheck(ctx, add)
		return report
	}
	if err := c.Healthz(ctx); err != nil {
		add("health", doctorFail, fmt.Sprintf("server unreachable: %v", err))
		skip("auth", "server unreachable")
		skip("group", "server unreachable")
		skip("quota", "server unreachable")
		addGitCheck(ctx, add)
		return report
	}
	add("health", doctorOK, "server answered /healthz")

	user, err := c.WhoAmI(ctx)
	if err != nil {
		add("auth", doctorFail, fmt.Sprintf("%s: %v", credentialMode(), err))
		skip("group", "requires authentication")
		skip("quota", "requires authentication")
		addGitCheck(ctx, add)
		return report
	}
	switch user.Status {
	case "active":
		add("auth", doctorOK, fmt.Sprintf("%s (%s), %s", user.Username, user.Role, credentialMode()))
	case "pending_approval":
		add("auth", doctorWarn, fmt.Sprintf("%s is pending approval (%s): active-only routes refuse until an administrator activates the tenant", user.Username, credentialMode()))
	case "suspended":
		add("auth", doctorFail, fmt.Sprintf("%s is suspended (%s): routes beyond /me refuse requests (TENANT_SUSPENDED)", user.Username, credentialMode()))
		skip("group", "requires an active tenant")
		skip("quota", "requires an active tenant")
		addGitCheck(ctx, add)
		return report
	default:
		add("auth", doctorFail, fmt.Sprintf("tenant status %q for %s (%s): routes beyond /me refuse requests", user.Status, user.Username, credentialMode()))
		skip("group", "requires an active tenant")
		skip("quota", "requires an active tenant")
		addGitCheck(ctx, add)
		return report
	}

	group, status, detail, err := resolveDoctorGroup(ctx, c, cmd)
	add("group", status, detail)
	if err != nil {
		skip("quota", "requires a group")
		addGitCheck(ctx, add)
		return report
	}
	if user.Status != "active" {
		skip("quota", "tenant approval required: the quota and billing checks wait for an active tenant (TENANT_PENDING_APPROVAL)")
		addGitCheck(ctx, add)
		return report
	}

	billing, err := c.BillingSummary(ctx, group)
	if err != nil {
		add("quota", doctorFail, fmt.Sprintf("cannot read billing: %v", err))
		addGitCheck(ctx, add)
		return report
	}
	if billing.GroupID != "" && billing.GroupID != group {
		add("quota", doctorFail, fmt.Sprintf("server bills group %q instead of %q", billing.GroupID, group))
		addGitCheck(ctx, add)
		return report
	}
	// The billing state leads the detail so a quota read failure cannot hide it.
	_, quotaErr := c.Quota(ctx, group)
	qStatus, qDetail := doctorOK, fmt.Sprintf("balance %s, %s this month", currency(billing.BalanceMicros, billing.Currency), currency(billing.MonthSpendMicros, billing.Currency))
	switch billing.BillingState {
	case "suspended":
		qStatus, qDetail = doctorFail, fmt.Sprintf("billing suspended for arrears; balance %s", currency(billing.BalanceMicros, billing.Currency))
	case "warning":
		qStatus, qDetail = doctorWarn, fmt.Sprintf("billing warning; balance %s", currency(billing.BalanceMicros, billing.Currency))
	}
	if quotaErr != nil {
		qStatus = doctorFail
		qDetail += fmt.Sprintf("; quota read failed: %v", quotaErr)
	}
	add("quota", qStatus, qDetail)
	addGitCheck(ctx, add)
	return report
}

// resolveDoctorGroup mirrors the resolution a submission does: --group, then the local
// default_group, then the server's default membership. An archived group fails the check.
func resolveDoctorGroup(ctx context.Context, c *heph.Client, cmd *cobra.Command) (group, status, detail string, err error) {
	memberships, err := c.Groups(ctx)
	if err != nil {
		return "", doctorFail, fmt.Sprintf("cannot list groups: %v", err), err
	}
	resolved, err := resolveGroup(cmd, "")
	if err != nil {
		return "", doctorFail, fmt.Sprintf("cannot read local defaults: %v", err), err
	}
	index := -1
	if resolved == "" {
		for i, m := range memberships {
			if m.Default {
				index = i
				break
			}
		}
	} else {
		for i, m := range memberships {
			if m.ID == resolved {
				index = i
				break
			}
		}
	}
	if index < 0 {
		if resolved == "" {
			return "", doctorFail, "no default group: run heph group use <group> or set default_group in the heph config", fmt.Errorf("no default group")
		}
		return "", doctorFail, fmt.Sprintf("group %q is not among your groups; run heph group ls", resolved), fmt.Errorf("unknown group %q", resolved)
	}
	m := memberships[index]
	if m.Status == "archived" {
		return m.ID, doctorFail, fmt.Sprintf("group %q is archived and refuses new workloads", m.ID), fmt.Errorf("group %q archived", m.ID)
	}
	detail = fmt.Sprintf("group %q (role %s", m.ID, m.Role)
	if m.Default {
		detail += ", default"
	}
	return m.ID, doctorOK, detail + ")", nil
}

// addGitCheck probes the local Git credential in the working directory, mirroring what a
// submission does. It never reports the secret, and a missing credential only warns: the
// Hephaestus login-token fallback keeps submissions working. With HEPH_TOKEN and
// HEPH_GIT_TOKEN set, submissions carry the token header instead, so a missing local
// credential is not a degradation.
func addGitCheck(ctx context.Context, add func(name, status, detail string)) {
	if _, err := exec.LookPath("git"); err != nil {
		add("git", doctorFail, "git not found in PATH: heph run submits from a Git checkout")
		return
	}
	repo, username, ok, err := heph.ProbeGitCredential(ctx, ".")
	switch {
	case err != nil:
		add("git", doctorSkip, fmt.Sprintf("no usable checkout here: %v", err))
	case !ok && os.Getenv("HEPH_TOKEN") != "" && os.Getenv("HEPH_GIT_TOKEN") != "":
		add("git", doctorOK, fmt.Sprintf("no local Git credential for %s: submissions carry HEPH_GIT_TOKEN instead", repo))
	case !ok:
		add("git", doctorWarn, fmt.Sprintf("no local Git credential for %s; submissions fall back to the Hephaestus login token", repo))
	default:
		add("git", doctorOK, fmt.Sprintf("local credential for %s (user %s)", repo, username))
	}
}

// credentialMode names the credential path the CLI will use, without printing any of it.
func credentialMode() string {
	if os.Getenv("HEPH_TOKEN") != "" {
		return "PAT via HEPH_TOKEN"
	}
	return "saved login (heph login)"
}
