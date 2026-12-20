//go:build windows

package mcp

import "os"

func shortTempDir() string {
	return os.TempDir()
}

func restrictSocketPermissions(string) {}
