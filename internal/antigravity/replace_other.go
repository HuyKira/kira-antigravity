//go:build !windows

package antigravity

import "os"

func replaceFile(src, dst string) error {
	return os.Rename(src, dst)
}
