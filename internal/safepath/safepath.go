// Package safepath provides fail-closed, symlink-aware path containment helpers
// for reading and deleting files strictly within a configured storage root.
package safepath

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrPathEscape is returned when a target path resolves outside the storage root,
// traverses an escaping symlink, or cannot be safely verified.
var ErrPathEscape = errors.New("path escapes storage root")

// ResolveContained verifies that targetPath resolves strictly inside baseDir,
// failing closed on any symlink resolution error, dangling symlink, or escape
// via an intermediate symlinked directory.
//
// Returns the canonical base directory, canonical target path, and relative
// path from the canonical base directory.
func ResolveContained(baseDir, targetPath string) (resolvedBase, resolvedTarget, relPath string, err error) {
	if strings.TrimSpace(baseDir) == "" || strings.TrimSpace(targetPath) == "" {
		return "", "", "", fmt.Errorf("%w: empty base or target path", ErrPathEscape)
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: abs base: %v", ErrPathEscape, err)
	}
	evalBase, err := filepath.EvalSymlinks(absBase)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: eval base: %v", ErrPathEscape, err)
	}

	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: abs target: %v", ErrPathEscape, err)
	}

	evalTarget, err := filepath.EvalSymlinks(absTarget)
	if err == nil {
		rel, ok := strictRel(evalBase, evalTarget)
		if !ok {
			return "", "", "", ErrPathEscape
		}
		return evalBase, evalTarget, rel, nil
	}

	if !errors.Is(err, os.ErrNotExist) {
		// Fail closed on permission errors, symlink loops (ELOOP), or invalid paths.
		return "", "", "", fmt.Errorf("%w: eval target: %v", ErrPathEscape, err)
	}

	// Target does not exist as a resolved path: first reject dangling symlinks.
	if fi, lerr := os.Lstat(absTarget); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", "", "", fmt.Errorf("%w: dangling symlink", ErrPathEscape)
	}

	// Walk up to the deepest existing ancestor, resolve its symlinks, and
	// verify the reconstructed target path stays strictly inside evalBase.
	reconstructed, err := resolveMissingTarget(absTarget)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrPathEscape, err)
	}

	rel, ok := strictRel(evalBase, reconstructed)
	if !ok {
		return "", "", "", ErrPathEscape
	}
	return evalBase, reconstructed, rel, nil
}

// OpenContained opens targetPath for reading strictly inside baseDir using both
// fail-closed symlink resolution and os.OpenRoot (preventing TOCTOU escapes).
//
// Returns ErrPathEscape if the path escapes baseDir, is a symlink/directory, or
// cannot be verified. Returns os.ErrNotExist if the path is safely contained
// inside baseDir but the file does not exist.
func OpenContained(baseDir, targetPath string) (*os.File, os.FileInfo, string, error) {
	evalBase, resolvedTarget, relPath, err := ResolveContained(baseDir, targetPath)
	if err != nil {
		return nil, nil, "", err
	}

	root, err := os.OpenRoot(evalBase)
	if err != nil {
		return nil, nil, "", fmt.Errorf("%w: open root: %v", ErrPathEscape, err)
	}
	defer root.Close()

	linfo, err := root.Lstat(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, "", err
		}
		return nil, nil, "", fmt.Errorf("%w: %v", ErrPathEscape, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, nil, "", fmt.Errorf("%w: refusing to open symlink", ErrPathEscape)
	}
	if linfo.IsDir() {
		return nil, nil, "", fmt.Errorf("%w: refusing to open directory", ErrPathEscape)
	}

	f, err := root.Open(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, "", err
		}
		return nil, nil, "", fmt.Errorf("%w: %v", ErrPathEscape, err)
	}

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, "", err
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, nil, "", fmt.Errorf("%w: refusing to open directory", ErrPathEscape)
	}

	return f, info, resolvedTarget, nil
}

// RemoveContained deletes targetPath strictly inside baseDir using both
// fail-closed symlink resolution and os.OpenRoot (preventing TOCTOU escapes).
//
// Returns the freed file size in bytes. If the path is safely contained within
// baseDir and the file is already absent, returns (0, nil).
func RemoveContained(baseDir, targetPath string) (int64, error) {
	evalBase, _, relPath, err := ResolveContained(baseDir, targetPath)
	if err != nil {
		return 0, err
	}

	root, err := os.OpenRoot(evalBase)
	if err != nil {
		return 0, fmt.Errorf("%w: open root: %v", ErrPathEscape, err)
	}
	defer root.Close()

	info, err := root.Lstat(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("%w: %v", ErrPathEscape, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, fmt.Errorf("%w: refusing to remove symlink", ErrPathEscape)
	}
	if info.IsDir() {
		return 0, fmt.Errorf("%w: refusing to remove directory", ErrPathEscape)
	}

	size := info.Size()
	if err := root.Remove(relPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	return size, nil
}

// resolveMissingTarget walks up from absTarget until an existing ancestor is
// found, resolves symlinks on that ancestor, and rejoins the missing suffix.
func resolveMissingTarget(absTarget string) (string, error) {
	var missing []string
	cur := filepath.Clean(absTarget)

	for {
		parent := filepath.Dir(cur)
		base := filepath.Base(cur)
		if parent == cur {
			return "", fmt.Errorf("no existing ancestor for %q", absTarget)
		}
		missing = append(missing, base)
		cur = parent

		if _, err := os.Lstat(cur); err == nil {
			evalAncestor, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", fmt.Errorf("eval ancestor: %w", evalErr)
			}
			// Rejoin missing segments in reverse order.
			parts := make([]string, 0, len(missing)+1)
			parts = append(parts, evalAncestor)
			for i := len(missing) - 1; i >= 0; i-- {
				parts = append(parts, missing[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("lstat ancestor: %w", err)
		}
	}
}

// strictRel returns the relative path from evalBase to evalTarget and true iff
// evalTarget is strictly nested beneath evalBase (not equal and not escaping).
func strictRel(evalBase, evalTarget string) (string, bool) {
	rel, err := filepath.Rel(evalBase, evalTarget)
	if err != nil {
		return "", false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return "", false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}
