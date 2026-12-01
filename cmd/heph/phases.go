package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

func devCommand(client func() (*heph.Client, error)) *cobra.Command {
	dev := &cobra.Command{Use: "dev", Aliases: []string{"devpod"}, Short: "Manage interactive development pods"}
	var req api.CreateDevPodRequest
	var applyStorage func(*api.WorkloadStorage) error
	var readProfile func() (launchProfile, error)
	create := &cobra.Command{Use: "create [name]", Short: "Create a development pod", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		input := req
		if len(args) == 1 {
			if cmd.Flags().Changed("name") {
				return fmt.Errorf("specify the DevPod name as an argument or with --name")
			}
			input.Name = args[0]
		}
		profile, err := readProfile()
		if err != nil {
			return err
		}
		profile.apply(cmd, &input.Flavor, &input.Image, &input.Env, &input.WorkloadStorage)
		if err := applyUserDefaults(cmd, &input.Flavor, &input.Image); err != nil {
			return err
		}
		if !cmd.Flags().Changed("port") {
			input.Ports = profile.Ports
		}
		if !cmd.Flags().Changed("on-idle") {
			input.OnIdle = profile.OnIdle
		}
		if !cmd.Flags().Changed("idle-timeout-minutes") {
			input.IdleTimeoutMinutes = profile.IdleTimeoutMinutes
		}
		if cmd.Flags().Changed("on-idle") && input.OnIdle == "" {
			return fmt.Errorf("--on-idle must be stop or off")
		}
		if err := applyStorage(&input.WorkloadStorage); err != nil {
			return err
		}
		result, err := c.CreateDevPod(cmd.Context(), input)
		if err != nil {
			return err
		}
		return printOutput(cmd, result)
	}}
	flags := create.Flags()
	flags.StringVar(&req.Name, "name", "", "DevPod name")
	flags.StringVar(&req.Flavor, "flavor", "", "compute flavor")
	flags.StringVar(&req.Image, "image", "", "workload image")
	flags.StringArrayVar(&req.Datasets, "dataset", nil, "dataset to mount (repeatable)")
	flags.StringToStringVar(&req.Env, "env", nil, "environment variables as KEY=VALUE")
	flags.IntSliceVar(&req.Ports, "port", nil, "container ports to expose")
	flags.SetNormalizeFunc(normalizeIdleTimeout)
	flags.StringVar(&req.OnIdle, "on-idle", "", "idle policy (stop or off)")
	flags.IntVar(&req.IdleTimeoutMinutes, "idle-timeout-minutes", 0, "idle timeout in minutes (alias: --idle-timeout)")
	applyStorage = workloadStorageFlags(create)
	readProfile = profileFlags(create)
	dev.AddCommand(create, jsonCommand(client, "ls", "List development pods", (*heph.Client).ListDevPods))
	dev.AddCommand(namedCommand(client, "delete", "Delete a development pod", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		return printDeletion(cmd, "name", name, c.DeleteDevPod(ctx, name))
	}))
	dev.AddCommand(namedCommand(client, "shell", "Open an interactive terminal", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		input, ok := cmd.InOrStdin().(*os.File)
		if !ok || !term.IsTerminal(int(input.Fd())) {
			return fmt.Errorf("heph dev shell requires a terminal")
		}
		conn, err := c.OpenTerminal(ctx, name)
		if err != nil {
			return err
		}
		return runTerminal(ctx, input, cmd.OutOrStdout(), conn)
	}))
	dev.AddCommand(&cobra.Command{Use: "port-forward name localPort:remotePort", Short: "Forward a development HTTP or WebSocket service to loopback",
		Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
			a, b, ok := strings.Cut(args[1], ":")
			local, e1 := strconv.ParseUint(a, 10, 16)
			remote, e2 := strconv.ParseUint(b, 10, 16)
			if !ok || e1 != nil || e2 != nil || local == 0 || remote < 1024 {
				return fmt.Errorf("expected localPort:remotePort with a remote port between 1024 and 65535")
			}
			c, err := client()
			if err != nil {
				return err
			}
			return c.PortForward(cmd.Context(), args[0], int(local), int(remote), cmd.OutOrStdout())
		}})
	addDevPodLifecycleCommands(dev, client)
	return dev
}

func runTerminal(ctx context.Context, input *os.File, output io.Writer, conn *websocket.Conn) error {
	defer conn.Close()
	fd := int(input.Fd())
	saved, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, saved)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	data := make(chan []byte)
	go func() {
		defer close(data)
		buf := make([]byte, 8192)
		for {
			n, err := input.Read(buf)
			if n > 0 {
				select {
				case data <- append([]byte(nil), buf[:n]...):
				case <-ctx.Done():
					return
				}
			}
			if err != nil || ctx.Err() != nil {
				return
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		send := func(msg api.TerminalMessage) bool {
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			return conn.WriteJSON(msg) == nil
		}
		width, height := 0, 0
		resize := func() bool {
			w, h, _ := term.GetSize(fd)
			if w <= 0 || h <= 0 || w > 65535 || h > 65535 || (w == width && h == height) {
				return true
			}
			width, height = w, h
			return send(api.TerminalMessage{Type: "resize", Width: uint16(w), Height: uint16(h)})
		}
		defer conn.Close()
		if !resize() {
			return
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !resize() {
					return
				}
			case buf, ok := <-data:
				if !ok || !send(api.TerminalMessage{Type: "stdin", Data: buf}) {
					return
				}
			}
		}
	}()
	for {
		var msg api.TerminalMessage
		if err := conn.ReadJSON(&msg); err != nil {
			if ctx.Err() != nil || websocket.IsCloseError(err, websocket.CloseNormalClosure) {
				return nil
			}
			return err
		}
		switch msg.Type {
		case "stdout":
			if _, err := output.Write(msg.Data); err != nil {
				return err
			}
		case "error":
			return errors.New(msg.Message)
		}
	}
}

func workflowCommand(client func() (*heph.Client, error)) *cobra.Command {
	command := &cobra.Command{Use: "workflow", Short: "Manage Argo pipelines"}
	var req api.SubmitWorkflowRequest
	var applyStorage func(*api.WorkloadStorage) error
	var manifest, specFile, workdir string
	var dirty bool
	var readProfile func() (launchProfile, error)
	submit := &cobra.Command{Use: "submit", Short: "Submit a workflow from a manifest or spec", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if (manifest == "") == (specFile == "") {
			return fmt.Errorf("specify exactly one of --manifest or --spec")
		}
		input := req
		if manifest != "" {
			data, err := os.ReadFile(manifest)
			if err != nil {
				return err
			}
			input.ManifestYAML = string(data)
		} else {
			file, err := os.Open(specFile)
			if err != nil {
				return err
			}
			defer file.Close()
			decoder := json.NewDecoder(file)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&input); err != nil {
				return err
			}
			if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
				return fmt.Errorf("workflow spec must contain one JSON object")
			}
		}
		flags := cmd.Flags()
		if flags.Changed("name") {
			input.Name = req.Name
		}
		if flags.Changed("flavor") {
			input.Flavor = req.Flavor
		}
		if flags.Changed("image") {
			input.Image = req.Image
		}
		if flags.Changed("dataset") {
			input.Datasets = req.Datasets
		}
		profile, err := readProfile()
		if err != nil {
			return err
		}
		if input.Flavor != "" {
			profile.Flavor = input.Flavor
		}
		if input.Image != "" {
			profile.Image = input.Image
		}
		if input.SHMSize != "" {
			profile.SHMSize = input.SHMSize
		}
		if input.ScratchSize != "" {
			profile.ScratchSize = input.ScratchSize
		}
		if input.MountWorkspace != nil {
			profile.MountWorkspace = input.MountWorkspace
		}
		if input.Mounts != nil {
			profile.Mounts = nil
		}
		if input.EnvSecrets != nil && !flags.Changed("env-secret") {
			profile.EnvSecrets = input.EnvSecrets
		}
		profile.apply(cmd, &input.Flavor, &input.Image, &input.Env, &input.WorkloadStorage)
		if flags.Changed("env") {
			if input.Env == nil {
				input.Env = make(map[string]string)
			}
			for key, value := range req.Env {
				input.Env[key] = value
			}
		}
		if err := applyUserDefaults(cmd, &input.Flavor, &input.Image); err != nil {
			return err
		}
		if dirty && workdir == "" {
			return fmt.Errorf("--dirty requires --working-dir")
		}
		if workdir != "" {
			git, err := heph.GitContext(cmd.Context(), workdir, dirty)
			if err != nil {
				return err
			}
			input.RepoURL, input.Commit, input.Patch = git.RepoURL, git.CommitSHA, git.Patch
		}
		if err := applyStorage(&input.WorkloadStorage); err != nil {
			return err
		}
		c, err := client()
		if err != nil {
			return err
		}
		ctx := cmd.Context()
		if workdir != "" {
			ctx = heph.WithLocalGitCredential(ctx, workdir, input.RepoURL, func(message string) {
				fmt.Fprintln(cmd.ErrOrStderr(), message)
			})
		}
		result, err := c.SubmitWorkflow(ctx, input)
		if err != nil {
			return err
		}
		return printOutput(cmd, result)
	}}
	flags := submit.Flags()
	flags.StringVarP(&manifest, "manifest", "f", "", "Argo Workflow YAML or JSON file")
	flags.StringVar(&specFile, "spec", "", "JSON request file containing steps or dag")
	flags.StringVar(&req.Name, "name", "", "workflow name")
	flags.StringVar(&req.Flavor, "flavor", "", "compute flavor")
	flags.StringVar(&req.Image, "image", "", "default workload image")
	flags.StringArrayVar(&req.Datasets, "dataset", nil, "dataset to mount (repeatable)")
	flags.StringToStringVar(&req.Env, "env", nil, "environment variables as KEY=VALUE")
	flags.StringVar(&workdir, "working-dir", "", "local Git working directory")
	flags.BoolVar(&dirty, "dirty", false, "include tracked staged and unstaged changes")
	applyStorage = workloadStorageFlags(submit)
	readProfile = profileFlags(submit)
	var follow bool
	var node string
	var tail int
	logs := namedCommand(client, "logs", "Read workflow node logs", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
		err := c.WorkflowLogs(ctx, name, node, tail, follow, cmd.OutOrStdout())
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	})
	logs.Flags().BoolVarP(&follow, "follow", "f", false, "follow logs as they arrive")
	logs.Flags().StringVar(&node, "node", "", "node ID, name, or display name")
	logs.Flags().IntVar(&tail, "tail", api.DefaultTailLines, "number of lines to read per node")
	list := jsonCommand(client, "ps", "List workflows", (*heph.Client).ListWorkflows)
	list.Aliases = []string{"ls"}
	command.AddCommand(submit, logs, list,
		namedCommand(client, "get", "Show workflow and node status", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
			result, err := c.GetWorkflow(ctx, name)
			if err != nil {
				return err
			}
			return printOutput(cmd, result)
		}),
		namedCommand(client, "cancel", "Terminate a workflow and retain its record", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
			if err := c.CancelWorkflow(ctx, name); err != nil {
				return err
			}
			return printStatus(cmd, "Termination requested for "+name+".", map[string]string{"name": name, "status": "termination_requested"})
		}),
		namedCommand(client, "delete", "Delete a workflow", func(ctx context.Context, c *heph.Client, cmd *cobra.Command, name string) error {
			return printDeletion(cmd, "name", name, c.DeleteWorkflow(ctx, name))
		}),
	)
	return command
}

func normalizeIdleTimeout(_ *pflag.FlagSet, name string) pflag.NormalizedName {
	if name == "idle-timeout" {
		return "idle-timeout-minutes"
	}
	return pflag.NormalizedName(name)
}

func namedCommand(client func() (*heph.Client, error), use, short string, run func(context.Context, *heph.Client, *cobra.Command, string) error) *cobra.Command {
	return &cobra.Command{Use: use + " name", Short: short, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := client()
		if err != nil {
			return err
		}
		return run(cmd.Context(), c, cmd, args[0])
	}}
}
