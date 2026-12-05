//go:build !linux

package videomedia

import (
	"errors"
	"os"
)

// Other release platforms retain the bot/storage but never decode unbounded
// media without the Linux kernel resource boundary and no-follow snapshot open.
func openVideoInput(string) (*os.File, error) {
	return nil, errors.New("local video extraction requires Linux resource guards")
}
