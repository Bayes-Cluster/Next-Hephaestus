package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/spf13/cobra"
)

func savedServer() (string, error) {
	cfg, err := loadUserConfig()
	if err != nil || cfg["server"] != "" {
		return cfg["server"], err
	}
	path, err := auth.CredentialsPath()
	if err != nil {
		return "", err
	}
	creds, err := auth.LoadCredentials(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return creds.Server, nil
}

func loginServer(cmd *cobra.Command, args []string, override string) (string, error) {
	if len(args) > 0 {
		return normalizeServer(args[0])
	}
	if override != "" {
		return normalizeServer(override)
	}
	server, err := savedServer()
	if err != nil {
		return "", err
	}
	if isTerminal(cmd.InOrStdin()) {
		if server == "" {
			fmt.Fprint(cmd.ErrOrStderr(), "Server URL (e.g. https://heph.example.com): ")
		} else {
			fmt.Fprintf(cmd.ErrOrStderr(), "Server URL [%s]: ", server)
		}
		input, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		if input = strings.TrimSpace(input); input != "" {
			server = input
		}
	}
	if server == "" {
		return "", errors.New("server URL required; use heph login <url>, --server, or HEPH_SERVER")
	}
	return normalizeServer(server)
}

func loginCommand(override func() string, clientFor func(string) (*heph.Client, error)) *cobra.Command {
	var issuer, clientID string
	login := &cobra.Command{Use: "login [url]", Short: "Log in using OAuth2 PKCE", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			server, err := loginServer(cmd, args, override())
			if err != nil {
				return err
			}
			cfg, err := loadUserConfig()
			if err != nil {
				return err
			}
			path, err := auth.CredentialsPath()
			if err != nil {
				return err
			}
			c, err := heph.NewClient(server, nil)
			if err != nil {
				return err
			}
			loginIssuer, loginClientID := issuer, clientID
			if loginIssuer == "" || loginClientID == "" {
				discovery, err := c.AuthConfig(cmd.Context())
				if err != nil {
					return err
				}
				if loginIssuer == "" {
					loginIssuer = discovery.IssuerURL
				}
				if loginClientID == "" {
					loginClientID = discovery.ClientID
				}
			}
			if loginIssuer == "" || loginClientID == "" {
				return errors.New("OIDC issuer and client ID are required")
			}
			credentials, err := auth.Login(cmd.Context(), server, loginIssuer, loginClientID, func(address string) {
				fmt.Fprintln(cmd.ErrOrStderr(), "Open this URL to sign in:", address)
				openBrowser(address)
			})
			if err != nil {
				return err
			}
			if err := credentials.Save(path); err != nil {
				return err
			}
			cfg["server"] = server
			if err := cfg.save(); err != nil {
				return fmt.Errorf("credentials saved, but could not save the config: %w", err)
			}
			if client, err := clientFor(server); err == nil {
				ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
				defer cancel()
				if identity, err := client.WhoAmI(ctx); err == nil {
					return printOutput(cmd, identity)
				}
			}
			return printStatus(cmd, "Signed in. Identity details unavailable.", map[string]string{"status": "signed_in", "server": server})
		}}
	login.Flags().StringVar(&issuer, "oidc-issuer", "", "OIDC issuer URL")
	login.Flags().StringVar(&clientID, "client-id", "", "OAuth public client ID")
	return login
}

func logoutCommand() *cobra.Command {
	return &cobra.Command{Use: "logout", Short: "Remove local login credentials", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path, err := auth.CredentialsPath()
			if err != nil {
				return err
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return printStatus(cmd, "Signed out.", map[string]string{"status": "signed_out"})
		}}
}
