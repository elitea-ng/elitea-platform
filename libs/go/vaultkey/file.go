package vaultkey

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ReadFile reads the mounted key-ring file under the rules a key file must
// meet, and fails closed on every other shape:
//
//   - the path is absolute and clean;
//   - it may resolve through the links a Kubernetes Secret volume creates
//     (<mount>/<name> -> ..data/<name>), but never outside the directory it
//     is mounted in;
//   - the target is a regular file of 1 to MaxFileBytes bytes;
//   - nobody but its owner may write it and nobody may execute it. A Secret
//     volume's files belong to root, so a pod without an fsGroup needs the
//     read bit for others (0444); a file that anyone else can change is
//     refused, because whoever can change the ring can choose the key new
//     project keys are wrapped under.
//
// Errors name FileEnvVar and the rule, never the content.
func ReadFile(path string) ([]byte, error) {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "\x00\r\n") {
		return nil, fmt.Errorf("%s must be an absolute, clean path", FileEnvVar)
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("%s: the key ring directory cannot be resolved: %w", FileEnvVar, pathError(err))
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("%s: the key ring file cannot be resolved: %w", FileEnvVar, pathError(err))
	}
	rel, err := filepath.Rel(dir, resolved)
	sep := string(filepath.Separator)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+sep) || strings.Count(rel, sep) > 1 {
		return nil, fmt.Errorf("%s: the key ring file resolves outside its mount directory", FileEnvVar)
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: the key ring file is not a regular file", FileEnvVar)
	}
	if info.Size() <= 0 || info.Size() > MaxFileBytes {
		return nil, fmt.Errorf("%s: the key ring file must be 1 to %d bytes", FileEnvVar, MaxFileBytes)
	}
	if info.Mode().Perm()&0o133 != 0 {
		return nil, fmt.Errorf("%s: the key ring file is executable or writable by group or others (mode %#o); "+
			"mount it read-only, 0400 or 0444", FileEnvVar, info.Mode().Perm())
	}
	file, err := os.Open(resolved)
	if err != nil {
		return nil, fmt.Errorf("%s: the key ring file is not readable by this process: %w", FileEnvVar, pathError(err))
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("%s: the key ring file changed while it was opened", FileEnvVar)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxFileBytes+1))
	if err != nil {
		clear(data)
		return nil, fmt.Errorf("%s: the key ring file cannot be read", FileEnvVar)
	}
	if len(data) == 0 || len(data) > MaxFileBytes {
		clear(data)
		return nil, fmt.Errorf("%s: the key ring file must be 1 to %d bytes", FileEnvVar, MaxFileBytes)
	}
	return data, nil
}

// pathError keeps the class of a file-system error (not found, permission)
// and drops nothing secret: the path is configuration, not material.
func pathError(err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return errors.New("no such file")
	case errors.Is(err, os.ErrPermission):
		return errors.New("permission denied")
	default:
		return err
	}
}
