package skillsmgmt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/seqyuan/ennote/ennoworker/internal/skills"
)

// Install drives the skills CLI and relocates its pi-agent output into
// Ennote's own namespaces: project installs land in <workspace>/.ennote/skills,
// global installs in UserRoot. The CLI has no target-directory flag (verified
// against `skills --help`), so the Worker moves the tree after a successful
// install; --copy guarantees real files rather than symlinks into a
// pi-managed store.
func (s *Service) Install(ctx context.Context, pkg, scope, cwd string) (string, error) {
	output, err := Install(ctx, pkg, scope, cwd)
	if err != nil {
		return output, err
	}
	if err := s.relocateInstalls(scope, cwd); err != nil {
		return output, fmt.Errorf("install succeeded but relocating skills failed: %w", err)
	}
	return output, nil
}

// Update is Install's counterpart for an already-installed skill.
func (s *Service) Update(ctx context.Context, install InstallInfo, cwd string) (string, error) {
	output, err := Update(ctx, install, cwd)
	if err != nil {
		return output, err
	}
	if err := s.relocateInstalls(install.Scope, cwd); err != nil {
		return output, fmt.Errorf("update succeeded but relocating skills failed: %w", err)
	}
	return output, nil
}

func (s *Service) relocateInstalls(scope, cwd string) error {
	if scope == "project" {
		piSkills := filepath.Join(cwd, ".pi", "skills")
		if err := moveSkillTree(piSkills, filepath.Join(cwd, ".ennote", "skills")); err != nil {
			return err
		}
		removeIfEmpty(piSkills)
		removeIfEmpty(filepath.Join(cwd, ".pi"))
		return nil
	}
	agentDir := piAgentDir(s.HomeDir)
	if err := moveSkillTree(filepath.Join(agentDir, "skills"), s.UserRoot); err != nil {
		return err
	}
	removeIfEmpty(filepath.Join(agentDir, "skills"))
	removeIfEmpty(agentDir)
	removeIfEmpty(filepath.Join(s.HomeDir, ".pi"))
	return nil
}

// RemoveGlobal removes a marketplace-installed global skill. Global installs
// are relocated into UserRoot, so removal is a direct delete guarded by the
// global lock: a user-authored skill without a lock entry is not removable
// through this path.
func (s *Service) RemoveGlobal(dir string) error {
	if s.UserRoot == "" || !isWithin(dir, s.UserRoot) {
		return fmt.Errorf("skill is not in the managed global skills root")
	}
	loaded, err := skills.Load(dir)
	if err != nil {
		return fmt.Errorf("load skill: %w", err)
	}
	entries := readSkillLock(globalLockPath(s.HomeDir))
	if _, ok := findLockEntry(entries, loaded.Manifest.ID); !ok {
		return fmt.Errorf("skill is not marketplace-installed")
	}
	return os.RemoveAll(dir)
}

// moveSkillTree moves every entry of src into dst (overwriting same-named
// entries: a reinstall/update replaces the old version). A missing src is a
// no-op. Rename falls back to copy+delete across filesystems.
func moveSkillTree(src, dst string) error {
	if src == dst {
		return nil
	}
	entries, err := os.ReadDir(src)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		from := filepath.Join(src, entry.Name())
		to := filepath.Join(dst, entry.Name())
		if err := os.RemoveAll(to); err != nil {
			return err
		}
		if err := os.Rename(from, to); err != nil {
			if err := copyTree(from, to); err != nil {
				return err
			}
			if err := os.RemoveAll(from); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func removeIfEmpty(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > 0 {
		return
	}
	_ = os.Remove(dir)
}
