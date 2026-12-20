//go:build !windows

package mcp

import (
	"os"
)

func shortTempDir() string {
	if fi, err := os.Stat("/tmp"); err == nil && fi.IsDir() {
		return "/tmp"
	}
	return os.TempDir()
}

func restrictSocketPermissions(path string) {
	_ = os.Chmod(path, 0o600)
}
