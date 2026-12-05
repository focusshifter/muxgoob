//go:build linux

package videomedia

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func TestMediaProcessHasKernelMemoryAndFileLimits(t *testing.T) {
	python, e := exec.LookPath("python3")
	if e != nil {
		t.Skip("python3 required for independent resource-limit probe")
	}
	script := `import resource
limit,hard=resource.getrlimit(resource.RLIMIT_AS)
assert 0 < limit <= 1073741824 and limit == hard, (limit,hard)
assert resource.getrlimit(resource.RLIMIT_FSIZE)==(8388608,8388608)
assert resource.getrlimit(resource.RLIMIT_CORE)==(0,0)
try:
    bytearray(limit+1048576)
except MemoryError:
    print("memory-bounded")
else:
    raise AssertionError("allocation exceeded kernel memory boundary")`
	raw, e := runLocal(context.Background(), python, t.TempDir(), 1024, "-c", script)
	if e != nil || !strings.Contains(string(raw), "memory-bounded") {
		t.Fatalf("media process not memory-bounded: %q %v", raw, e)
	}
}
