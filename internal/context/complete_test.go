package context

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildFileIndex_HonorsGitignoreAndDefaults(t *testing.T) {
	root := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.log\nsecret/\n!keep.log\n"), 0644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "node_modules", "pkg"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "node_modules", "pkg", "index.js"), []byte(""), 0644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "secret"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "secret", "key.txt"), []byte("x"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "debug.log"), []byte("log"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "keep.log"), []byte("keep"), 0644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "cmd"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "cmd", "tui.go"), []byte("package cmd\n"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "cmd", "tui_view.go"), []byte("package cmd\n"), 0644))

	idx, err := BuildFileIndex(root, 100)
	require.NoError(t, err)

	var paths []string
	for _, e := range idx.Entries() {
		paths = append(paths, e.Path)
	}

	assert.Contains(t, paths, "cmd/")
	assert.Contains(t, paths, "cmd/tui.go")
	assert.Contains(t, paths, "cmd/tui_view.go")
	assert.Contains(t, paths, "keep.log")
	assert.NotContains(t, paths, "debug.log")
	assert.NotContains(t, paths, "secret/")
	assert.NotContains(t, paths, "secret/key.txt")
	assert.NotContains(t, paths, ".git/")
	assert.NotContains(t, paths, "node_modules/")
}

func TestFileIndex_FuzzySearchRanksBasenameAndConsecutiveMatches(t *testing.T) {
	idx := &FileIndex{
		entries: []FileEntry{
			{Path: "internal/ui/theme.go"},
			{Path: "cmd/tui_view.go"},
			{Path: "cmd/tui.go"},
			{Path: "docs/tutorial_guide.md"},
		},
	}

	results := idx.Search("tuigo", 5)
	require.NotEmpty(t, results)
	assert.Equal(t, "cmd/tui.go", results[0].Path)

	results2 := idx.Search("tview", 5)
	require.NotEmpty(t, results2)
	assert.Equal(t, "cmd/tui_view.go", results2[0].Path)

	// Empty query returns entries sorted by depth then name.
	all := idx.Search("", 10)
	require.Len(t, all, 4)
	assert.Equal(t, "cmd/tui.go", all[0].Path)
}

func TestFuzzyScore_NonMatch(t *testing.T) {
	_, ok := FuzzyScore("xyz", "cmd/tui.go")
	assert.False(t, ok)
}
