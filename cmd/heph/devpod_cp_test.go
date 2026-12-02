package main

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	heph "github.com/Bayes-Cluster/Next-Hephaestus/internal/client"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestDevPodCopy(t *testing.T) {
	for _, tc := range []struct {
		name, source, entry string
		kind                byte
		truncated           bool
		wantRequests        int
		wantError           bool
	}{
		{"binary", "pod:/workspace/report", "report", tar.TypeReg, false, 1, false},
		{"source traversal", "pod:/workspace/../report", "report", tar.TypeReg, false, 0, true},
		{"archive traversal", "pod:/workspace/report", "../report", tar.TypeReg, false, 1, true},
		{"symlink", "pod:/workspace/report", "report", tar.TypeSymlink, false, 1, true},
		{"truncated", "pod:/workspace/report", "report", tar.TypeReg, true, 1, true},
		{"oversized", "pod:/workspace/report", "report", tar.TypeReg, false, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte{0, 255, 128, 10}
			if tc.name == "oversized" {
				data = make([]byte, devPodCopyMaxBytes+1)
			}
			var archive bytes.Buffer
			tw := tar.NewWriter(&archive)
			h := &tar.Header{Name: tc.entry, Typeflag: tc.kind, Mode: 0600}
			if tc.kind == tar.TypeReg {
				h.Size = int64(len(data))
			} else {
				h.Linkname = "/etc/passwd"
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if tc.kind == tar.TypeReg {
				if _, err := tw.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			requests := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Method + " " + r.URL.Path
				_ = json.NewEncoder(w).Encode(api.DevPodExecResult{
					Stdout: base64.StdEncoding.EncodeToString(archive.Bytes()), Truncated: tc.truncated,
				})
			}))
			defer srv.Close()
			dst := filepath.Join(t.TempDir(), "local")
			cmd := devCommand(func() (*heph.Client, error) {
				return heph.NewClient(srv.URL, nil)
			})
			cmd.SetArgs([]string{"cp", tc.source, dst})
			if err := cmd.Execute(); (err != nil) != tc.wantError {
				t.Fatalf("copy error = %v", err)
			}
			if len(requests) != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", len(requests), tc.wantRequests)
			}
			if tc.wantRequests == 1 {
				if got := <-requests; got != "POST /api/v1/devpods/pod/exec" {
					t.Fatalf("request = %s", got)
				}
			}
			got, err := os.ReadFile(dst)
			if tc.wantError {
				if !os.IsNotExist(err) {
					t.Fatalf("failed copy left a destination: %v", err)
				}
			} else if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("destination = %v, %v", got, err)
			}
		})
	}
}

func TestDevPodCopyShell(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	for _, tc := range []struct {
		name, failingTool, diagnostic string
		size                          int
	}{
		{"binary", "", "", devPodCopyMaxBytes},
		{"archive limit", "", "archive", 1 << 20},
		{"producer failure", "tar", "create", 4},
		{"encoder failure", "base64", "encode", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Repeat([]byte{255, 0, 128, 10}, tc.size/4)
			const name = "-report with spaces"
			if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			if tc.failingTool != "" {
				if err := os.WriteFile(filepath.Join(bin, tc.failingTool), []byte("#!/bin/sh\nexit 7\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			argv := devPodCopyArgs("/workspace/" + name)
			if argv[0] != "/bin/sh" {
				t.Fatalf("shell = %s", argv[0])
			}
			argv[len(argv)-2] = root
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), "COPYFILE_DISABLE=1", "TMPDIR="+scratch, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if tc.diagnostic != "" {
				if err == nil || !strings.Contains(stderr.String(), tc.diagnostic) || len(out) != 0 {
					t.Fatalf("failure = %v, stderr = %q, stdout bytes = %d", err, &stderr, len(out))
				}
			} else {
				if err != nil {
					t.Fatalf("shell: %v: %s", err, &stderr)
				}
				got, err := readDevPodCopy(string(out), name)
				if err != nil || !bytes.Equal(got, data) {
					t.Fatalf("decoded %d bytes, want %d: %v", len(got), len(data), err)
				}
			}
			entries, err := os.ReadDir(scratch)
			if err != nil || len(entries) != 0 {
				t.Fatalf("temporary archive cleanup: %v, %v", entries, err)
			}
		})
	}
}
