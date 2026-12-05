package videomedia

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
)

const resourceLimiterPath = "/usr/bin/prlimit"

// Apply kernel limits BEFORE executing any decoder, including ffprobe. RLIMIT_AS
// bounds total process virtual address space, not just one decoder allocation.
// One admitted analysis at a time keeps aggregate media memory bounded too.
func resourceLimitArgs(executable string, args []string) []string {
	prefix := []string{"--as=1073741824:1073741824", "--fsize=8388608:8388608", "--core=0:0", "--", executable}
	return append(prefix, args...)
}

// LimitedCommand executes an administrator-selected absolute binary under Linux
// prlimit: <=1 GiB address space, <=8 MiB per regular output file, no core dump.
// Missing/unsupported prlimit fails closed; never fall back to an unbounded exec.
func LimitedCommand(ctx context.Context, executable string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, resourceLimiterPath, resourceLimitArgs(executable, args)...)
	if !filepath.IsAbs(executable) {
		cmd.Err = errors.New("trusted absolute media executable required")
	}
	return cmd
}
