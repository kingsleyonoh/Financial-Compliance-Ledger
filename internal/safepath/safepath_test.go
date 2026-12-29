package safepath_test

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/safepath"
)

func mustSymlinkOrSkip(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		t.Skipf("symlinks unavailable in this environment: %v", err)
	}
}

func TestSafePath_OpenAndRemove_ValidNestedFile(t *testing.T) {
	baseDir := t.TempDir()
	nested := filepath.Join(baseDir, "tenant-a", "report.html")
	require.NoError(t, os.MkdirAll(filepath.Dir(nested), 0o755))
	require.NoError(t, os.WriteFile(nested, []byte("hello report"), 0o644))

	f, info, resolved, err := safepath.OpenContained(baseDir, nested)
	require.NoError(t, err)
	assert.Equal(t, int64(len("hello report")), info.Size())
	assert.NotEmpty(t, resolved)
	body, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	assert.Equal(t, "hello report", string(body))

	freed, err := safepath.RemoveContained(baseDir, nested)
	require.NoError(t, err)
	assert.Equal(t, int64(len("hello report")), freed)
	_, statErr := os.Stat(nested)
	assert.True(t, os.IsNotExist(statErr))
}

func TestSafePath_RejectsTraversalAndOutsidePaths(t *testing.T) {
	baseDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	require.NoError(t, os.WriteFile(outsideFile, []byte("secret"), 0o644))

	traversal := filepath.Join(baseDir, "..", filepath.Base(outsideDir), "secret.txt")

	for _, target := range []string{outsideFile, traversal, baseDir} {
		f, _, _, err := safepath.OpenContained(baseDir, target)
		assert.Nil(t, f)
		assert.ErrorIs(t, err, safepath.ErrPathEscape)

		_, err = safepath.RemoveContained(baseDir, target)
		assert.ErrorIs(t, err, safepath.ErrPathEscape)
	}

	_, err := os.Stat(outsideFile)
	assert.NoError(t, err, "outside file must never be deleted")
}

func TestSafePath_RejectsIntermediateSymlinkDirEscape(t *testing.T) {
	baseDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "sensitive.txt")
	require.NoError(t, os.WriteFile(outsideFile, []byte("do not touch"), 0o644))

	// Create an intermediate symlinked directory inside baseDir pointing outside.
	linkDir := filepath.Join(baseDir, "escaped-dir")
	mustSymlinkOrSkip(t, outsideDir, linkDir)

	viaSymlinkDir := filepath.Join(linkDir, "sensitive.txt")

	f, _, _, err := safepath.OpenContained(baseDir, viaSymlinkDir)
	assert.Nil(t, f)
	assert.ErrorIs(t, err, safepath.ErrPathEscape)

	_, err = safepath.RemoveContained(baseDir, viaSymlinkDir)
	assert.ErrorIs(t, err, safepath.ErrPathEscape)

	// Missing file inside an escaping symlinked directory must also fail closed.
	missingViaSymlinkDir := filepath.Join(linkDir, "nonexistent.pdf")
	f, _, _, err = safepath.OpenContained(baseDir, missingViaSymlinkDir)
	assert.Nil(t, f)
	assert.ErrorIs(t, err, safepath.ErrPathEscape)

	_, err = safepath.RemoveContained(baseDir, missingViaSymlinkDir)
	assert.ErrorIs(t, err, safepath.ErrPathEscape)

	// Outside file must remain intact.
	data, err := os.ReadFile(outsideFile)
	require.NoError(t, err)
	assert.Equal(t, "do not touch", string(data))
}

func TestSafePath_RejectsLeafAndDanglingSymlinks(t *testing.T) {
	baseDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.pdf")
	require.NoError(t, os.WriteFile(outsideFile, []byte("secret"), 0o644))

	leafLink := filepath.Join(baseDir, "evil.pdf")
	mustSymlinkOrSkip(t, outsideFile, leafLink)

	f, _, _, err := safepath.OpenContained(baseDir, leafLink)
	assert.Nil(t, f)
	assert.ErrorIs(t, err, safepath.ErrPathEscape)

	_, err = safepath.RemoveContained(baseDir, leafLink)
	assert.ErrorIs(t, err, safepath.ErrPathEscape)

	danglingLink := filepath.Join(baseDir, "dangling.pdf")
	mustSymlinkOrSkip(t, filepath.Join(outsideDir, "does-not-exist.pdf"), danglingLink)

	f, _, _, err = safepath.OpenContained(baseDir, danglingLink)
	assert.Nil(t, f)
	assert.ErrorIs(t, err, safepath.ErrPathEscape)

	_, err = safepath.RemoveContained(baseDir, danglingLink)
	assert.ErrorIs(t, err, safepath.ErrPathEscape)

	_, err = os.Stat(outsideFile)
	assert.NoError(t, err)
}

func TestSafePath_MissingFileInsideValidRoot(t *testing.T) {
	baseDir := t.TempDir()
	missing := filepath.Join(baseDir, "already-deleted.html")

	f, _, _, err := safepath.OpenContained(baseDir, missing)
	assert.Nil(t, f)
	assert.ErrorIs(t, err, os.ErrNotExist)

	freed, err := safepath.RemoveContained(baseDir, missing)
	assert.NoError(t, err)
	assert.Equal(t, int64(0), freed)
}

func TestSafePath_NonExistentBaseFailsClosed(t *testing.T) {
	missingBase := filepath.Join(t.TempDir(), "does-not-exist")
	target := filepath.Join(missingBase, "file.pdf")

	_, _, _, err := safepath.ResolveContained(missingBase, target)
	assert.ErrorIs(t, err, safepath.ErrPathEscape)
}
