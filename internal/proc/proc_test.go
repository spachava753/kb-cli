package proc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The test binary stands in for the commands, so the tests need no shell.
func TestMain(m *testing.M) {
	switch os.Getenv("KB_PROC_TEST_ROLE") {
	case "parent":
		// Start a child that inherits stdout, then wait for it.
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "KB_PROC_TEST_ROLE=child")
		child.Stdout = os.Stdout
		if err := child.Run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case "child":
		// Listen for as long as the process lives and report where.
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			panic(err)
		}
		addrFile := os.Getenv("KB_PROC_TEST_ADDR_FILE")
		if err := os.WriteFile(addrFile+".tmp", []byte(l.Addr().String()), 0600); err != nil {
			panic(err)
		}
		if err := os.Rename(addrFile+".tmp", addrFile); err != nil {
			panic(err)
		}
		time.Sleep(time.Minute)
		os.Exit(0)
	case "exit":
		fmt.Println("output")
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func TestRunKillsProcessTreeOnCancel(t *testing.T) {
	addrFile := filepath.Join(t.TempDir(), "addr")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(), "KB_PROC_TEST_ROLE=parent", "KB_PROC_TEST_ADDR_FILE="+addrFile)
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.WaitDelay = 10 * time.Second
	done := make(chan error, 1)
	go func() { done <- Run(cmd) }()

	var addr string
	for deadline := time.Now().Add(20 * time.Second); addr == ""; time.Sleep(20 * time.Millisecond) {
		if data, err := os.ReadFile(addrFile); err == nil {
			addr = string(data)
		} else if time.Now().After(deadline) {
			t.Fatal("grandchild did not start")
		}
	}
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("grandchild should be running: %v", err)
	}
	conn.Close()

	cancel()
	select {
	case err = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	// ErrWaitDelay would mean the grandchild outlived the parent and kept stdout open.
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("expected the command to be killed, got %v (output %q)", err, out.String())
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			break
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("grandchild is still running after cancel")
		}
	}
}

func TestRunReportsOutputAndExitCode(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), os.Args[0])
	cmd.Env = append(os.Environ(), "KB_PROC_TEST_ROLE=exit")
	var out strings.Builder
	cmd.Stdout = &out
	err := Run(cmd)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 || out.String() != "output\n" {
		t.Fatalf("err=%v output=%q", err, out.String())
	}
}
