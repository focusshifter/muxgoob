//go:build linux

package videomedia

import (
	"os"
	"syscall"
)

func openVideoInput(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}
