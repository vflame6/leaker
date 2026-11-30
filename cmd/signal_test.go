//go:build !windows

package cmd

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestSignalContext_SecondSignalExits130 runs a helper process whose "run"
// ignores cancellation: the first SIGINT cancels the context, the second
// exits at once with code 130.
func TestSignalContext_SecondSignalExits130(t *testing.T) {
	if os.Getenv("LEAKER_SIGNAL_HELPER") == "1" {
		ctx, stop := signalContext()
		defer stop()
		fmt.Println("ready")
		<-ctx.Done()
		fmt.Println("cancelled")
		time.Sleep(time.Minute) // a run that does not stop
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalContext_SecondSignalExits130$")
	cmd.Env = append(os.Environ(), "LEAKER_SIGNAL_HELPER=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	lines := bufio.NewScanner(stdout)
	expect := func(want string) {
		t.Helper()
		for lines.Scan() {
			if lines.Text() == want {
				return
			}
		}
		t.Fatalf("helper never printed %q", want)
	}

	expect("ready")
	_ = cmd.Process.Signal(syscall.SIGINT)
	expect("cancelled")
	_ = cmd.Process.Signal(syscall.SIGINT)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 130 {
			t.Fatalf("helper ended with %v, want exit code 130", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second SIGINT did not exit the process")
	}
}

// syncBuffer is a bytes.Buffer safe to read while the process writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type runningLeaker struct {
	cmd            *exec.Cmd
	stdin          *os.File // the write end of the stdin pipe
	stdout, stderr *syncBuffer
	done           chan struct{}
	code           int
}

// startLeaker starts the binary with stdin connected to an open pipe that
// sends nothing unless the test writes to r.stdin, like a CI job or a script
// with an idle stdin.
func startLeaker(t *testing.T, args ...string) *runningLeaker {
	t.Helper()
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdinWrite.Close(); _ = stdinRead.Close() })

	r := &runningLeaker{stdin: stdinWrite, stdout: &syncBuffer{}, stderr: &syncBuffer{}, done: make(chan struct{})}
	r.cmd = exec.Command(leakerBin(t), args...)
	r.cmd.Env = testEnv(t)
	r.cmd.Stdin = stdinRead
	r.cmd.Stdout, r.cmd.Stderr = r.stdout, r.stderr
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = r.cmd.Wait()
		r.code = r.cmd.ProcessState.ExitCode()
		close(r.done)
	}()
	t.Cleanup(func() {
		select {
		case <-r.done:
		default:
			_ = r.cmd.Process.Kill()
			<-r.done
		}
	})
	return r
}

// waitExit waits up to timeout for the process to exit.
func (r *runningLeaker) waitExit(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(timeout):
		t.Fatalf("leaker still running after %v\nstderr:\n%s", timeout, r.stderr)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestCLI_PositionalTargetDoesNotWaitForStdin: an open, idle stdin is not
// read when a target is given.
func TestCLI_PositionalTargetDoesNotWaitForStdin(t *testing.T) {
	r := startLeaker(t, "email", "jane@example.com", "-s", "local", "--no-color")
	r.waitExit(t, 20*time.Second)
	if r.code != 0 {
		t.Fatalf("exit code %d, want 0\nstderr:\n%s", r.code, r.stderr)
	}
	if !strings.Contains(r.stderr.String(), "Found 0 leaks for jane@example.com") {
		t.Errorf("the target was not searched:\n%s", r.stderr)
	}
}

// TestCLI_SigintWhileWaitingOnStdinExits130: waiting for targets on stdin
// does not block an interrupt.
func TestCLI_SigintWhileWaitingOnStdinExits130(t *testing.T) {
	r := startLeaker(t, "email", "--no-color")
	waitUntil(t, "startup", func() bool { return strings.Contains(r.stderr.String(), "Loading provider config") })
	time.Sleep(200 * time.Millisecond) // let it reach the read

	start := time.Now()
	if err := r.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	r.waitExit(t, 5*time.Second)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("exited %v after SIGINT, want under 1s", elapsed)
	}
	if r.code != 130 {
		t.Errorf("exit code %d, want 130\nstderr:\n%s", r.code, r.stderr)
	}
}

// TestCLI_SigintDuringRunExits130Once: an interrupt during a run, after a
// target was searched and while more may come on stdin, stops it with a
// single "Interrupted" line and exit code 130.
func TestCLI_SigintDuringRunExits130Once(t *testing.T) {
	r := startLeaker(t, "email", "-s", "local", "--no-color")
	if _, err := r.stdin.WriteString("user0@example.com\n"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the first target", func() bool {
		return strings.Contains(r.stderr.String(), "Found 0 leaks for user0@example.com")
	})
	if err := r.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	r.waitExit(t, 5*time.Second)

	stderr := r.stderr.String()
	if r.code != 130 {
		t.Errorf("exit code %d, want 130\nstderr:\n%s", r.code, stderr)
	}
	if n := strings.Count(stderr, "Interrupted"); n != 1 {
		t.Errorf("%d \"Interrupted\" lines, want 1\nstderr:\n%s", n, stderr)
	}
}
