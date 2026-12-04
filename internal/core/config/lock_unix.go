//go:build unix

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// keepMode gives f the permission bits of info, the file f replaces. Group bits
// apply only while f keeps that file's group. When docket cannot set that group,
// f gets no group access.
func keepMode(f *os.File, info os.FileInfo) error {
	mode := info.Mode().Perm()
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || f.Chown(-1, int(st.Gid)) != nil {
		mode &^= 0o070
	}
	return f.Chmod(mode)
}

// lockConfig takes an exclusive lock on the directory that holds path and
// returns the function that releases it. The lock is on the directory because
// the rename that writes path replaces the file. A directory that does not
// exist holds no config.toml to race over, so lockConfig then takes no lock.
func lockConfig(path string) (func(), error) {
	dir, err := os.Open(filepath.Dir(path))
	if errors.Is(err, fs.ErrNotExist) {
		return func() {}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		dir.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() {
		_ = syscall.Flock(int(dir.Fd()), syscall.LOCK_UN)
		dir.Close()
	}, nil
}
