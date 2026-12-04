package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const jobLogFileLimit = 64 << 20

func installLogHelper(path string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	src, err := os.Open(executable)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
}

type jobLog struct {
	mu      sync.Mutex
	queue   chan []byte
	dropped bool
}

func (l *jobLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.dropped {
		select {
		case l.queue <- append([]byte(nil), p...):
		default:
			l.dropped = true
		}
	}
	return len(p), nil
}

func runWithLog(root, path string, argv []string, limit int) int {
	return runWithLogOpen(argv, limit, func() (io.WriteCloser, int64, error) {
		file, err := openJobLog(root, path)
		if err != nil {
			return nil, 0, err
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			file.Close()
			return nil, 0, errors.Join(err, errors.New("expected a regular workspace log file"))
		}
		return file, info.Size(), nil
	})
}

func runWithLogOpen(argv []string, limit int, open func() (io.WriteCloser, int64, error)) int {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr

	log := &jobLog{queue: make(chan []byte, 32)}
	cmd.Stdout = io.MultiWriter(os.Stdout, log)
	cmd.Stderr = io.MultiWriter(os.Stderr, log)
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return 127
		}
		return 126
	}
	flushed := make(chan error, 1)
	go func() { flushed <- flushJobLog(log.queue, int64(limit), open) }()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case sig := <-signals:
			_ = syscall.Kill(-cmd.Process.Pid, sig.(syscall.Signal))
		case err := <-done:
			close(log.queue)
			select {
			case writeErr := <-flushed:
				if writeErr != nil {
					fmt.Fprintln(os.Stderr, "heph: workspace log incomplete:", writeErr)
				} else if log.dropped {
					fmt.Fprintln(os.Stderr, "heph: workspace log incomplete: write queue full")
				}
			case <-time.After(time.Second):
				fmt.Fprintln(os.Stderr, "heph: workspace log incomplete: flush deadline exceeded")
			}
			if errors.Is(err, exec.ErrWaitDelay) {
				return cmd.ProcessState.ExitCode()
			}
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
					return 128 + int(status.Signal())
				}
				return exit.ExitCode()
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			return 0
		}
	}
}

func flushJobLog(queue <-chan []byte, limit int64, open func() (io.WriteCloser, int64, error)) (err error) {
	file, size, err := open()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	for p := range queue {
		remaining := max(0, limit-size)
		n, err := file.Write(p[:min(int64(len(p)), remaining)])
		if err != nil {
			return err
		}
		size += int64(n)
		if n != len(p) {
			return fmt.Errorf("file limit reached (%d bytes)", limit)
		}
	}
	return nil
}

func openJobLog(root, path string) (*os.File, error) {
	name := filepath.Base(path)
	if path != filepath.Join(root, "logs", name) || name == ".log" || !strings.HasSuffix(name, ".log") {
		return nil, errors.New("invalid workspace log path")
	}
	const directoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	rootFD, err := unix.Open(root, directoryFlags, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(rootFD)
	if err := unix.Mkdirat(rootFD, "logs", 0755); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, err
	}
	logsFD, err := unix.Openat(rootFD, "logs", directoryFlags, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(logsFD)
	fd, err := unix.Openat(logsFD, name, unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0644)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
