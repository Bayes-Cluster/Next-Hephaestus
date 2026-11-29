package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/mcp"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newRoot().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRoot() *cobra.Command {
	root := &cobra.Command{Use: "heph", Short: "Submit and manage Next-Hephaestus workloads", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().Bool("json", false, "output JSON instead of formatted tables/cards")
	server := root.PersistentFlags().String("server", os.Getenv("HEPH_SERVER"), "Next-Hephaestus server URL")
	var credentialMu sync.Mutex
	client := func() (*heph.Client, error) {
		path, err := auth.CredentialsPath()
		if err != nil {
			return nil, err
		}
		base := *server
		if base == "" {
			creds, loadErr := auth.LoadCredentials(path)
			switch {
			case loadErr == nil:
				base = creds.Server
			case errors.Is(loadErr, os.ErrNotExist):
				base = "http://127.0.0.1:8080"
			default:
				return nil, loadErr
			}
		}
		return heph.NewClient(base, func(ctx context.Context) (string, string, error) {
			credentialMu.Lock()
			defer credentialMu.Unlock()
			creds, err := auth.LoadCredentials(path)
			if errors.Is(err, os.ErrNotExist) {
				return "", "", errors.New("run heph login first")
			}
			if err != nil {
				return "", "", err
			}
			if strings.TrimRight(base, "/") != creds.Server {
				return "", "", errors.New("run heph login for this server")
			}
			changed, err := creds.Refresh(ctx)
			if err != nil {
				return "", "", err
			}
			if changed {
				if err := creds.Save(path); err != nil {
					return "", "", err
				}
			}
			return creds.IDToken, creds.Token.AccessToken, nil
		})
	}

	var issuer, clientID string
	login := &cobra.Command{Use: "login", Short: "Log in using OAuth2 PKCE", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if *server == "" {
			return errors.New("set --server or HEPH_SERVER")
		}
		c, err := heph.NewClient(*server, nil)
		if err != nil {
			return err
		}
		if issuer == "" || clientID == "" {
			discovery, err := c.AuthConfig(cmd.Context())
			if err != nil {
				return err
			}
			if issuer == "" {
				issuer = discovery.IssuerURL
			}
			if clientID == "" {
				clientID = discovery.ClientID
			}
		}
		if issuer == "" || clientID == "" {
			return errors.New("OIDC issuer and client ID are required")
		}
		credentials, err := auth.Login(cmd.Context(), *server, issuer, clientID, func(address string) {
			fmt.Fprintln(cmd.ErrOrStderr(), "Open this URL to sign in:", address)
			openBrowser(address)
		})
		if err != nil {
			return err
		}
		path, err := auth.CredentialsPath()
		if err != nil {
			return err
		}
		if err := credentials.Save(path); err != nil {
			return err
		}
		return printStatus(cmd, "Signed in.", map[string]string{"status": "signed_in"})
	}}
	login.Flags().StringVar(&issuer, "oidc-issuer", "", "OIDC issuer URL")
	login.Flags().StringVar(&clientID, "client-id", "", "OAuth public client ID")
	root.AddCommand(login)
	root.AddCommand(
		jsonCommand(client, "whoami", "Show the current user and tenant", (*heph.Client).WhoAmI),
		jsonCommand(client, "flavors", "List compute flavors", (*heph.Client).Flavors),
		jsonCommand(client, "images", "List allowed container images", (*heph.Client).Images),
		jsonCommand(client, "datasets", "List available datasets", (*heph.Client).Datasets),
		jsonCommand(client, "quota", "Show queue quota and usage", (*heph.Client).Quota),
		jsonCommand(client, "usage", "Show active workloads and tenant quota", (*heph.Client).Usage),
		jsonCommand(client, "billing", "Show the current balance and usage costs", (*heph.Client).BillingSummary),
		eventsCommand(client),
		devCommand(client),
		syncCommand(client),
		workflowCommand(client),
		volumeCommand(client),
		dataCommand(client),
		secretCommand(client),
		jsonCommand(client, "ps", "List jobs", func(c *heph.Client, ctx context.Context) ([]api.JobInfo, error) { return c.Jobs(ctx, 0) }),
	)
	input := heph.SubmitInput{}
	var applyStorage func(*api.WorkloadStorage) error
	var readProfile func() (launchProfile, error)
	var replicas int32
	run := &cobra.Command{Use: "run [flags] -- command [args...]", Aliases: []string{"job", "jobset"}, Short: "Submit the current Git checkout as a job", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		reqInput := input
		profile, err := readProfile()
		if err != nil {
			return err
		}
		profile.apply(cmd, &reqInput.Flavor, &reqInput.Image, &reqInput.Env, &reqInput.WorkloadStorage)
		if cmd.CalledAs() == "jobset" && !cmd.Flags().Changed("kind") {
			reqInput.Kind = api.KindJobSet
		}
		if err := applyStorage(&reqInput.WorkloadStorage); err != nil {
			return err
		}
		reqInput.Command = args
		if reqInput.WorkingDir == "" {
			reqInput.WorkingDir = "."
		}
		reqInput.WorkingDir, err = filepath.Abs(reqInput.WorkingDir)
		if err != nil {
			return err
		}
		if cmd.Flags().Changed("replicas") {
			reqInput.Replicas = &replicas
		}
		req, err := reqInput.Request(cmd.Context())
		if err != nil {
			return err
		}
		result, err := c.Submit(cmd.Context(), req)
		if err != nil {
			return err
		}
		return printOutput(cmd, result)
	}}
	flags := run.Flags()
	flags.StringVar(&input.Name, "name", "", "job name")
	flags.StringVar(&input.Flavor, "flavor", "", "compute flavor")
	flags.StringVar(&input.Image, "image", "", "workload image")
	flags.StringVar(&input.Kind, "kind", api.KindJob, "workload kind (job or jobset)")
	flags.Int32Var(&replicas, "replicas", 1, "number of indexed JobSet pods")
	flags.StringArrayVar(&input.Datasets, "dataset", nil, "dataset to mount (repeatable)")
	flags.StringToStringVar(&input.Env, "env", nil, "environment variables as KEY=VALUE")
	flags.BoolVar(&input.IncludeDirtyDiff, "dirty", false, "include tracked staged and unstaged changes")
	flags.StringVar(&input.WorkingDir, "working-dir", "", "local Git working directory")
	applyStorage = workloadStorageFlags(run)
	readProfile = profileFlags(run)
	root.AddCommand(run)
	var follow bool
	var pod string
	var tail int
	logs := &cobra.Command{Use: "logs job-name", Short: "Read job logs", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		err = c.Logs(cmd.Context(), args[0], pod, tail, follow, cmd.OutOrStdout())
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}}
	logs.Flags().BoolVarP(&follow, "follow", "f", false, "follow logs as they arrive")
	logs.Flags().StringVar(&pod, "pod", "", "specific job pod")
	logs.Flags().IntVar(&tail, "tail", api.DefaultTailLines, "number of lines to read per pod")
	root.AddCommand(logs)
	root.AddCommand(&cobra.Command{Use: "cancel job-name", Short: "Cancel a job", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		if err := c.Cancel(cmd.Context(), args[0]); err != nil {
			return err
		}
		return printStatus(cmd, args[0], map[string]string{"name": args[0], "status": "cancelled"})
	}})
	root.AddCommand(&cobra.Command{Use: "mcp", Short: "Serve Next-Hephaestus tools over stdio MCP", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		err = heph.NewServer(c).Run(cmd.Context(), &sdk.StdioTransport{})
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}})
	return root
}

func jsonCommand[T any](client func() (*heph.Client, error), use, short string, call func(*heph.Client, context.Context) (T, error)) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		value, err := call(c, cmd.Context())
		if err != nil {
			return err
		}
		return printOutput(cmd, value)
	}}
}

func printJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func openBrowser(address string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", address)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", address)
	default:
		cmd = exec.Command("xdg-open", address)
	}
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}
