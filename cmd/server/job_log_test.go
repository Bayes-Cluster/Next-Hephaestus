package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestJobLogProcess(t *testing.T) {
	if os.Getenv("HEPH_TEST_JOB_LOG") == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				if os.Args[i+1] == "blocked-writer" {
					os.Exit(runWithLogOpen(os.Args[i+2:], 8, func() (io.WriteCloser, int64, error) {
						return blockedLogWriter{}, 0, nil
					}))
				}
				os.Exit(runWithLog(os.Getenv("HEPH_TEST_LOG_ROOT"), os.Args[i+1], os.Args[i+2:], 8))
			}
		}
		t.Fatal("missing child command")
	}
	dir := t.TempDir()
	child := func(path, script string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestJobLogProcess$", "--", path, "/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(), "HEPH_TEST_JOB_LOG=1", "HEPH_TEST_LOG_ROOT="+dir)
		return cmd
	}
	log := filepath.Join(dir, "logs", "pod.log")
	for _, path := range []string{log, filepath.Join(log, "unwritable")} {
		cmd := child(path, "printf 12345678; sleep 0.1; printf 'still running\\n' >&2; exit 42")
		output, err := cmd.CombinedOutput()
		if cmd.ProcessState.ExitCode() != 42 || !bytes.Contains(output, []byte("12345678")) ||
			!bytes.Contains(output, []byte("still running")) {
			t.Fatalf("exit/output: %v, %q", err, output)
		}
	}
	if data, err := os.ReadFile(log); err != nil || string(data) != "12345678" {
		t.Fatalf("bounded log: %q, %v", data, err)
	}
	for _, tc := range []struct{ path, warning string }{
		{log, "file limit reached"},
		{"blocked-writer", "flush deadline exceeded"},
		{filepath.Join(log, "unwritable"), "workspace log incomplete"},
	} {
		cmd := child(tc.path, "printf retained-output; exit 42")
		done := make(chan struct{})
		var output []byte
		go func() { output, _ = cmd.CombinedOutput(); close(done) }()
		select {
		case <-done:
			if cmd.ProcessState.ExitCode() != 42 || !bytes.Contains(output, []byte(tc.warning)) || !bytes.Contains(output, []byte("retained-output")) {
				t.Fatalf("degraded log %q: %s", tc.path, output)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("workspace log blocked helper exit: %s", tc.path)
		}
	}
	both := filepath.Join(dir, "logs", "both.log")
	if out, err := child(both, "printf out; printf err >&2").CombinedOutput(); err != nil {
		t.Fatalf("copy both streams: %s, %v", out, err)
	}
	if data, err := os.ReadFile(both); err != nil || (string(data) != "outerr" && string(data) != "errout") {
		t.Fatalf("combined log: %q, %v", data, err)
	}
	ready := filepath.Join(dir, "ready")
	cmd := child(filepath.Join(dir, "logs", "signal.log"), "trap 'exit 23' TERM; echo $$ > "+strconv.Quote(ready)+"; while :; do sleep 1; done")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer cmd.Process.Kill()
	deadline := time.Now().Add(5 * time.Second)
	for {
		pid, err := os.ReadFile(ready)
		if group, errParse := strconv.Atoi(strings.TrimSpace(string(pid))); err == nil && errParse == nil {
			defer syscall.Kill(-group, syscall.SIGKILL)
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child never became ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if cmd.ProcessState.ExitCode() != 23 {
			t.Fatalf("SIGTERM did not reach child: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SIGTERM forwarding timed out")
	}
}

type blockedLogWriter struct{}

func TestOpenJobLogPolicy(t *testing.T) {
	for _, kind := range []string{"directory", "regular file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			logs := filepath.Join(root, "logs")
			var err error
			switch kind {
			case "regular file":
				err = os.WriteFile(logs, nil, 0600)
			case "symlink":
				err = os.Symlink(t.TempDir(), logs)
			}
			if err != nil {
				t.Fatal(err)
			}
			file, err := openJobLog(root, logs+"/pod.log")
			if file != nil {
				defer file.Close()
			}
			if (err == nil) != (kind == "directory") {
				t.Fatalf("unexpected open result: %v", err)
			}
		})
	}
	root := t.TempDir()
	logs := filepath.Join(root, "logs")
	if err := os.Mkdir(logs, 0700); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(logs, "link.log")
	if err := os.Symlink(filepath.Join(logs, "pod.log"), fileLink); err != nil {
		t.Fatal(err)
	}
	rootLink := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(root, rootLink); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ root, path string }{
		{root, fileLink},
		{root, filepath.Join(t.TempDir(), "logs", "pod.log")},
		{rootLink, filepath.Join(rootLink, "logs", "pod.log")},
	} {
		if file, err := openJobLog(tc.root, tc.path); err == nil {
			file.Close()
			t.Errorf("unexpectedly opened %q", tc.path)
		}
	}
}

func (blockedLogWriter) Write([]byte) (int, error) { select {} }
func (blockedLogWriter) Close() error              { return nil }
