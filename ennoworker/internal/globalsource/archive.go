package globalsource

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Archiving a global Hero moves its whole object directory — hero.md, every
// published revision, every other file the author put there — under
// agents/heroes/.archive/<handle>/. The handle stays the same, so restoring is
// a move back and nothing has to be re-authored.
//
// The archive directory is named with a leading dot, which objectIDPattern
// rejects: ListHeroes, Hero resolution, and revision reads all address
// agents/heroes/<handle> directly and never look inside it, so an archived Hero
// is unreachable from the composer and from new Runs without any extra check.
// Runs that already started keep the configuration they froze.
const heroArchiveDirName = ".archive"

// HeroArchiveDir is where archived global Heroes live.
func (s Store) HeroArchiveDir() string { return filepath.Join(s.HeroesDir(), heroArchiveDirName) }

// ArchiveHero moves one global Hero into the archive. A handle that is already
// archived, or missing, is an error rather than a no-op: the caller asked to
// change a state that is not the state on disk.
func (s Store) ArchiveHero(id string) error {
	if !objectIDPattern.MatchString(id) {
		return fmt.Errorf("invalid object id %q", id)
	}
	unlock := lockSource(filepath.Join(s.HeroesDir(), id))
	defer unlock()
	if err := requireObjectDir(s.HeroesDir(), id); err != nil {
		return err
	}
	archiveDir, err := s.ensureHeroArchiveDir()
	if err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(archiveDir, id)); err == nil {
		return fmt.Errorf("an archived Hero named %q already exists: restore or delete it first", id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(filepath.Join(s.HeroesDir(), id), filepath.Join(archiveDir, id)); err != nil {
		return fmt.Errorf("archive Hero: %w", err)
	}
	if err := syncDirectory(archiveDir); err != nil {
		return err
	}
	return syncDirectory(s.HeroesDir())
}

// RestoreHero moves an archived Hero back into the active catalog. Restoring
// onto a handle that is active again (the author re-created it while it was
// archived) fails instead of overwriting either object.
func (s Store) RestoreHero(id string) error {
	if !objectIDPattern.MatchString(id) {
		return fmt.Errorf("invalid object id %q", id)
	}
	unlock := lockSource(filepath.Join(s.HeroesDir(), id))
	defer unlock()
	archiveDir := s.HeroArchiveDir()
	if err := requireObjectDir(archiveDir, id); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(s.HeroesDir(), id)); err == nil {
		return fmt.Errorf("a Hero named %q already exists: rename or remove it before restoring", id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(filepath.Join(archiveDir, id), filepath.Join(s.HeroesDir(), id)); err != nil {
		return fmt.Errorf("restore Hero: %w", err)
	}
	if err := syncDirectory(s.HeroesDir()); err != nil {
		return err
	}
	return syncDirectory(archiveDir)
}

// DeleteArchivedHero removes an archived Hero for good, revisions included. It
// refuses an active Hero: permanent deletion goes through the archive so a
// mis-click cannot destroy an object that was still in use.
func (s Store) DeleteArchivedHero(id string) error {
	if !objectIDPattern.MatchString(id) {
		return fmt.Errorf("invalid object id %q", id)
	}
	unlock := lockSource(filepath.Join(s.HeroesDir(), id))
	defer unlock()
	archiveDir := s.HeroArchiveDir()
	if err := requireObjectDir(archiveDir, id); err != nil {
		return err
	}
	return deleteObjectDir(archiveDir, id)
}

// ListArchivedHeroes reads the archive with the same parsing and error
// reporting as ListHeroes, so an archived row shows the same name and the same
// "why this file is unreadable" line it showed before it was archived.
func (s Store) ListArchivedHeroes() ([]HeroEntry, error) {
	return listObjectDirs(s.HeroArchiveDir(), "hero.md", nil, func(id, path string, data []byte) HeroEntry {
		return heroEntryFromSource(id, path, data)
	})
}

// ensureHeroArchiveDir creates agents/heroes/.archive (0700) and refuses a
// symlinked or non-directory archive. ensureSourceDir cannot be used: it
// validates every segment against objectIDPattern, which exists to reject
// exactly this kind of dot-name, so the archive is created by hand under the
// same rules.
func (s Store) ensureHeroArchiveDir() (string, error) {
	if err := os.MkdirAll(s.HeroesDir(), 0o700); err != nil {
		return "", fmt.Errorf("create source root: %w", err)
	}
	archiveDir := s.HeroArchiveDir()
	info, err := os.Lstat(archiveDir)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("source directory %q must be a regular directory", archiveDir)
		}
		return archiveDir, nil
	case !errors.Is(err, os.ErrNotExist):
		return "", err
	}
	if err := os.Mkdir(archiveDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("create Hero archive: %w", err)
	}
	return archiveDir, nil
}

// requireObjectDir answers "is this a real object directory under root" —
// present, not a symlink, and a directory.
func requireObjectDir(root, id string) error {
	path := filepath.Join(root, id)
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("source object %q must be a regular directory", path)
	}
	return nil
}
