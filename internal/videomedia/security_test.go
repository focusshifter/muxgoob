//go:build linux

package videomedia

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Re-exec this test binary to exercise the real exec.CommandContext boundary.
func TestCommandHelper(t *testing.T) {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[len(os.Args)-1] {
	case "video-helper-overflow":
		fmt.Print(strings.Repeat("x", 2<<20))
		os.Exit(0)
	case "video-helper-stderr":
		fmt.Fprint(os.Stderr, strings.Repeat("x", 2<<20))
		fmt.Print("ok")
		os.Exit(0)
	case "video-helper-sleep":
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
}
func TestLocalCommandBounds(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runPipedCommand(context.Background(), binary, t.TempDir(), 1024, "-test.run=^TestCommandHelper$", "--", "video-helper-overflow"); err == nil {
		t.Fatal("unbounded output accepted")
	}
	out, err := runPipedCommand(context.Background(), binary, t.TempDir(), 1024, "-test.run=^TestCommandHelper$", "--", "video-helper-stderr")
	if err != nil || string(out) != "ok" {
		t.Fatalf("bounded log drain: %q %v", out, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := runPipedCommand(ctx, binary, t.TempDir(), 1024, "-test.run=^TestCommandHelper$", "--", "video-helper-sleep"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline not enforced: %v", err)
	}
}
func TestRejectNonRegularWithoutBlocking(t *testing.T) {
	root := t.TempDir()
	e := &Extractor{config: DefaultConfig()}
	if _, err := e.Extract(context.Background(), root); err == nil {
		t.Fatal("directory accepted")
	}
	fifo := filepath.Join(root, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Extract(context.Background(), fifo); err == nil {
		t.Fatal("FIFO accepted")
	}
	regular := filepath.Join(root, "regular")
	if err := os.WriteFile(regular, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(root, "symlink")
	if err := os.Symlink(regular, symlink); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Extract(context.Background(), symlink); err == nil {
		t.Fatal("symlink accepted")
	}
}
