package context

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const defaultMaxIndexEntries = 5000

// FileEntry represents a workspace file or directory relative to the index root.
type FileEntry struct {
	Path  string
	IsDir bool
}

// FileIndex holds a .gitignore-aware list of workspace files and directories for
// fast interactive @ autocomplete.
type FileIndex struct {
	root    string
	entries []FileEntry
}

type gitignoreRule struct {
	pattern  string
	dirOnly  bool
	rooted   bool
	negated  bool
	hasSlash bool
}

var defaultIgnoredDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	".next":        true,
	"dist":         true,
	"build":        true,
	"vendor":       true,
	"target":       true,
	"__pycache__":  true,
	".venv":        true,
	"venv":         true,
}

// BuildFileIndex walks root while honoring .gitignore rules and default noisy
// directories, returning up to maxEntries workspace files and directories.
func BuildFileIndex(root string, maxEntries int) (*FileIndex, error) {
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		root = wd
	}
	if maxEntries <= 0 {
		maxEntries = defaultMaxIndexEntries
	}

	rules := loadGitignoreRules(filepath.Join(root, ".gitignore"))
	entries := make([]FileEntry, 0, 256)

	errStop := fs.SkipAll
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		name := d.Name()
		isDir := d.IsDir()

		if isDir && defaultIgnoredDirs[name] {
			return filepath.SkipDir
		}
		if isIgnoredByRules(relSlash, name, isDir, rules) {
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}

		display := relSlash
		if isDir {
			display += "/"
		}
		entries = append(entries, FileEntry{
			Path:  display,
			IsDir: isDir,
		})
		if len(entries) >= maxEntries {
			return errStop
		}
		return nil
	})
	if err != nil && err != errStop {
		return nil, err
	}

	return &FileIndex{
		root:    root,
		entries: entries,
	}, nil
}

// Entries returns a copy of all indexed workspace entries.
func (idx *FileIndex) Entries() []FileEntry {
	if idx == nil {
		return nil
	}
	out := make([]FileEntry, len(idx.entries))
	copy(out, idx.entries)
	return out
}

// Search returns up to limit entries matching query using subsequence fuzzy
// scoring. Empty query returns shallowest entries first.
func (idx *FileIndex) Search(query string, limit int) []FileEntry {
	if idx == nil || len(idx.entries) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = 12
	}
	q := strings.TrimSpace(query)
	if q == "" {
		cp := make([]FileEntry, len(idx.entries))
		copy(cp, idx.entries)
		sort.SliceStable(cp, func(i, j int) bool {
			di := strings.Count(strings.TrimSuffix(cp[i].Path, "/"), "/")
			dj := strings.Count(strings.TrimSuffix(cp[j].Path, "/"), "/")
			if di != dj {
				return di < dj
			}
			return cp[i].Path < cp[j].Path
		})
		if len(cp) > limit {
			cp = cp[:limit]
		}
		return cp
	}

	type scoredEntry struct {
		entry FileEntry
		score int
	}
	var matches []scoredEntry
	for _, e := range idx.entries {
		if score, ok := FuzzyScore(q, e.Path); ok {
			matches = append(matches, scoredEntry{entry: e, score: score})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if len(matches[i].entry.Path) != len(matches[j].entry.Path) {
			return len(matches[i].entry.Path) < len(matches[j].entry.Path)
		}
		return matches[i].entry.Path < matches[j].entry.Path
	})

	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]FileEntry, len(matches))
	for i, m := range matches {
		out[i] = m.entry
	}
	return out
}

// FuzzyScore computes a subsequence match score for query against candidate.
// Returns (0, false) when query is not a case-insensitive subsequence of candidate.
func FuzzyScore(query, candidate string) (int, bool) {
	qRunes := []rune(strings.ToLower(strings.TrimSpace(query)))
	if len(qRunes) == 0 {
		return 1, true
	}
	cRunes := []rune(strings.ToLower(candidate))
	if len(qRunes) > len(cRunes) {
		return 0, false
	}

	// Find basename start index for basename-match bonuses.
	trimmed := strings.TrimSuffix(strings.ToLower(candidate), "/")
	baseStart := strings.LastIndex(trimmed, "/") + 1

	qi := 0
	score := 0
	consecutive := 0
	lastMatchIdx := -2

	for ci, cr := range cRunes {
		if qi < len(qRunes) && cr == qRunes[qi] {
			score += 10
			if ci == lastMatchIdx+1 {
				consecutive++
				score += 8 * consecutive
			} else {
				consecutive = 0
			}
			if ci == 0 || isWordBoundary(cRunes[ci-1]) {
				score += 14
			}
			if ci >= baseStart {
				score += 6
			}
			lastMatchIdx = ci
			qi++
		}
	}

	if qi < len(qRunes) {
		return 0, false
	}

	// Exact prefix / substring bonuses.
	lowerCand := string(cRunes)
	lowerQ := string(qRunes)
	if strings.HasPrefix(lowerCand, lowerQ) {
		score += 40
	} else if strings.Contains(lowerCand, lowerQ) {
		score += 20
	}
	if baseStart < len(cRunes) && strings.HasPrefix(lowerCand[baseStart:], lowerQ) {
		score += 35
	}

	// Mild penalty for deeper/longer paths so tighter matches win.
	score -= len(cRunes) / 4
	return score, true
}

func isWordBoundary(r rune) bool {
	return r == '/' || r == '\\' || r == '_' || r == '-' || r == '.' || r == ' '
}

func loadGitignoreRules(path string) []gitignoreRule {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var rules []gitignoreRule
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var r gitignoreRule
		if strings.HasPrefix(line, "!") {
			r.negated = true
			line = strings.TrimPrefix(line, "!")
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if strings.HasPrefix(line, "/") {
			r.rooted = true
			line = strings.TrimPrefix(line, "/")
		}
		line = filepath.ToSlash(line)
		if line == "" {
			continue
		}
		r.hasSlash = strings.Contains(line, "/")
		r.pattern = line
		rules = append(rules, r)
	}
	return rules
}

func isIgnoredByRules(relSlash, name string, isDir bool, rules []gitignoreRule) bool {
	ignored := false
	for _, r := range rules {
		if r.dirOnly && !isDir {
			continue
		}
		matched := false
		if r.rooted || r.hasSlash {
			matched = matchGlob(r.pattern, relSlash)
		} else {
			matched = matchGlob(r.pattern, name)
		}
		if matched {
			ignored = !r.negated
		}
	}
	return ignored
}

func matchGlob(pattern, target string) bool {
	if strings.Contains(pattern, "**") {
		// Simple ** support: strip **/ prefix or /** suffix or check segment containment.
		clean := strings.ReplaceAll(pattern, "**/", "")
		clean = strings.ReplaceAll(clean, "/**", "")
		if ok, _ := filepath.Match(clean, filepath.Base(target)); ok {
			return true
		}
		return strings.Contains(target, strings.Trim(clean, "*"))
	}
	ok, err := filepath.Match(pattern, target)
	return err == nil && ok
}
