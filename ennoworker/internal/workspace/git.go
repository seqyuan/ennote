package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// IsGitRepo reports whether root is a git working tree: a canonical repository
// (.git directory) or a linked worktree (.git file pointing at an admin dir).
// It only inspects the filesystem; it never runs git.
func IsGitRepo(root string) bool {
	info, err := os.Lstat(filepath.Join(root, ".git"))
	if err != nil {
		return false
	}
	return info.IsDir() || info.Mode().IsRegular()
}

// CommonGitDir resolves the shared git directory for a working tree. For a
// canonical repository it is <root>/.git. For a linked worktree the .git file
// holds "gitdir: <admin>", and <admin>/commondir (a relative path) points back
// at the shared git directory that owns objects and refs. Resolution is purely
// filesystem-based so it works without a git binary and inside tests.
func CommonGitDir(root string) (string, error) {
	_, common, err := resolveGitDirs(root)
	return common, err
}

// resolveGitDirs returns the working tree's admin git directory and its shared
// common git directory. For a canonical repository both are <root>/.git; for a
// linked worktree the admin dir comes from the .git file and the common dir
// from <admin>/commondir.
func resolveGitDirs(root string) (string, string, error) {
	gitPath := filepath.Join(root, ".git")
	info, err := os.Lstat(gitPath)
	if err != nil {
		return "", "", fmt.Errorf("not a git working tree: %w", err)
	}
	if info.IsDir() {
		clean := filepath.Clean(gitPath)
		return clean, clean, nil
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("unexpected .git entry at %s", gitPath)
	}
	data, err := os.ReadFile(gitPath)
	if err != nil {
		return "", "", fmt.Errorf("read worktree .git file: %w", err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", "", fmt.Errorf("malformed worktree .git file: %q", line)
	}
	admin := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if admin == "" {
		return "", "", fmt.Errorf("empty gitdir in worktree .git file")
	}
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(root, admin)
	}
	admin = filepath.Clean(admin)
	commonData, err := os.ReadFile(filepath.Join(admin, "commondir"))
	if err != nil {
		if os.IsNotExist(err) {
			return admin, admin, nil
		}
		return "", "", fmt.Errorf("read worktree commondir: %w", err)
	}
	common := strings.TrimSpace(string(commonData))
	if common == "" {
		return admin, admin, nil
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(admin, common)
	}
	return admin, filepath.Clean(common), nil
}
