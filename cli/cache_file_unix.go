//go:build !windows

package main

import (
	"os"
	"syscall"
)

func prepareCacheDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return checkCacheDir(dir)
}

func checkCacheDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 || !ok || stat.Uid != uint32(os.Geteuid()) {
		return os.ErrPermission
	}
	return nil
}

func newPrivateCacheTemp(dir string) (*os.File, error) {
	return os.CreateTemp(dir, ".claude-cache-*")
}
