package globalsource

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
)

// Archiving a Graph moves its whole object directory — graph.yaml, every
// published revision, every Graph-local Hero — under agents/graphs/.archive/<id>/.
// The id stays the same, so restoring is a move back and nothing is re-authored.
//
// The archive directory is named with a leading dot, which objectIDPattern
// rejects: ListGraphs, Graph resolution, and revision reads all address
// agents/graphs/<id> directly and never look inside it, so an archived Graph is
// unreachable from new Runs and from binding resolution without any extra check.
// Runs that already started keep the definition they froze.
const graphArchiveDirName = ".archive"

// GraphArchiveDir is where archived Graphs live.
func (s Store) GraphArchiveDir() string { return filepath.Join(s.GraphsDir(), graphArchiveDirName) }

// ArchiveGraph moves one Graph into the archive. An id that is already archived,
// or missing, is an error rather than a no-op: the caller asked to change a state
// that is not the state on disk.
func (s Store) ArchiveGraph(id string) error {
	if !objectIDPattern.MatchString(id) {
		return fmt.Errorf("invalid object id %q", id)
	}
	unlock := lockSource(filepath.Join(s.GraphsDir(), id))
	defer unlock()
	if err := requireObjectDir(s.GraphsDir(), id); err != nil {
		return err
	}
	archiveDir, err := s.ensureGraphArchiveDir()
	if err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(archiveDir, id)); err == nil {
		return fmt.Errorf("an archived Graph named %q already exists: restore or delete it first", id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(filepath.Join(s.GraphsDir(), id), filepath.Join(archiveDir, id)); err != nil {
		return fmt.Errorf("archive Graph: %w", err)
	}
	if err := syncDirectory(archiveDir); err != nil {
		return err
	}
	return syncDirectory(s.GraphsDir())
}

// RestoreGraph moves an archived Graph back into the active catalog. Restoring
// onto an id that is active again (the author re-created it while it was
// archived) fails instead of overwriting either object.
func (s Store) RestoreGraph(id string) error {
	if !objectIDPattern.MatchString(id) {
		return fmt.Errorf("invalid object id %q", id)
	}
	unlock := lockSource(filepath.Join(s.GraphsDir(), id))
	defer unlock()
	archiveDir := s.GraphArchiveDir()
	if err := requireObjectDir(archiveDir, id); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(s.GraphsDir(), id)); err == nil {
		return fmt.Errorf("a Graph named %q already exists: rename or remove it before restoring", id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(filepath.Join(archiveDir, id), filepath.Join(s.GraphsDir(), id)); err != nil {
		return fmt.Errorf("restore Graph: %w", err)
	}
	if err := syncDirectory(s.GraphsDir()); err != nil {
		return err
	}
	return syncDirectory(archiveDir)
}

// DeleteArchivedGraph removes an archived Graph for good, revisions and local
// Heroes included. It refuses an active Graph: permanent deletion goes through
// the archive so a mis-click cannot destroy an object that was still in use.
func (s Store) DeleteArchivedGraph(id string) error {
	if !objectIDPattern.MatchString(id) {
		return fmt.Errorf("invalid object id %q", id)
	}
	unlock := lockSource(filepath.Join(s.GraphsDir(), id))
	defer unlock()
	archiveDir := s.GraphArchiveDir()
	if err := requireObjectDir(archiveDir, id); err != nil {
		return err
	}
	return deleteObjectDir(archiveDir, id)
}

// ListArchivedGraphs reads the archive with the same parsing and error reporting
// as ListGraphs, so an archived row shows the same name and the same "why this
// file is unreadable" line it showed before it was archived.
func (s Store) ListArchivedGraphs() ([]GraphEntry, error) {
	return listObjectDirs(s.GraphArchiveDir(), graphSourceName, nil, graphEntryFromSource)
}

// graphEntryFromSource parses one graph.yaml into a catalog row. Active and
// archived Graphs share the parsing rule so an archived row reports the same
// name and error line it reported before it was archived.
func graphEntryFromSource(id, path string, data []byte) GraphEntry {
	entry := GraphEntry{ID: id, Name: id, SourceKind: SourceKindGraph, Path: path}
	if data == nil {
		entry.Error = "read source files"
		return entry
	}
	definition, err := agentflow.ParseDefinition(data)
	if err != nil {
		entry.Error = err.Error()
		return entry
	}
	if definition.ID != id {
		entry.Error = fmt.Sprintf("Graph id %q must match directory %q", definition.ID, id)
		return entry
	}
	entry.Name = definition.Name
	if entry.Name == "" {
		entry.Name = definition.ID
	}
	entry.Flow = definition
	entry.Digest, err = AgentFlowDigest(definition)
	if err != nil {
		entry.Error = err.Error()
	}
	return entry
}

// ensureGraphArchiveDir creates agents/graphs/.archive (0700) and refuses a
// symlinked or non-directory archive. ensureSourceDir cannot be used: it
// validates every segment against objectIDPattern, which exists to reject
// exactly this kind of dot-name, so the archive is created by hand.
func (s Store) ensureGraphArchiveDir() (string, error) {
	if err := os.MkdirAll(s.GraphsDir(), 0o700); err != nil {
		return "", fmt.Errorf("create source root: %w", err)
	}
	archiveDir := s.GraphArchiveDir()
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
		return "", fmt.Errorf("create Graph archive: %w", err)
	}
	return archiveDir, nil
}
