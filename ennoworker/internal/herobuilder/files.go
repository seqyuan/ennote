package herobuilder

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Threads live under agents/heroes/.builder/<threadID>/. The dot-name is excluded
// from the Hero catalog by objectIDPattern, exactly like .archive, so a creation
// thread is never mistaken for a Hero and never resolvable by a Run.
const builderDirName = ".builder"

type threadMetadata struct {
	SchemaVersion  int       `json:"schemaVersion"`
	ID             string    `json:"id"`
	ModelProfileID string    `json:"modelProfileId,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

func (s *Service) builderRoot() string {
	return filepath.Join(s.Sources.HeroesDir(), builderDirName)
}

func (s *Service) threadDir(id string) string {
	return filepath.Join(s.builderRoot(), id)
}

func (s *Service) ensureThreadDir(id string) error {
	return os.MkdirAll(filepath.Join(s.threadDir(id), "proposals"), 0o700)
}

func (s *Service) writeThreadMetadata(id string, metadata threadMetadata) error {
	return writeJSONAtomic(filepath.Join(s.threadDir(id), "thread.json"), metadata)
}

func (s *Service) readThreadMetadata(id string) (threadMetadata, error) {
	var metadata threadMetadata
	contents, err := os.ReadFile(filepath.Join(s.threadDir(id), "thread.json"))
	if err != nil {
		return metadata, err
	}
	if err := json.Unmarshal(contents, &metadata); err != nil {
		return metadata, fmt.Errorf("decode Hero Builder thread: %w", err)
	}
	if metadata.SchemaVersion != 1 || metadata.ID != id {
		return metadata, fmt.Errorf("Hero Builder thread identity is invalid")
	}
	return metadata, nil
}

func (s *Service) readThread(id string) (*Thread, error) {
	if !validThreadID(id) {
		return nil, fmt.Errorf("invalid Hero Builder thread id %q", id)
	}
	info, err := os.Lstat(s.threadDir(id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("Hero Builder thread %q: %w", id, os.ErrNotExist)
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("Hero Builder thread %q must be a regular directory", id)
	}
	thread := &Thread{ID: id, Messages: []Message{}}
	if metadata, err := s.readThreadMetadata(id); err == nil {
		thread.ModelProfileID = metadata.ModelProfileID
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	messages, err := s.readMessages(id)
	if err != nil {
		return nil, err
	}
	thread.Messages = messages
	proposal, err := s.pendingProposal(id)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	thread.Proposal = proposal
	return thread, nil
}

func (s *Service) readMessages(id string) ([]Message, error) {
	messages := []Message{}
	file, err := os.Open(filepath.Join(s.threadDir(id), "messages.jsonl"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return messages, nil
		}
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		var message Message
		if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
			return nil, fmt.Errorf("decode Hero Builder message: %w", err)
		}
		if message.ThreadID != id || message.Ordinal != len(messages)+1 || (message.Role != "user" && message.Role != "assistant") {
			return nil, fmt.Errorf("Hero Builder message sequence is invalid")
		}
		messages = append(messages, message)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return messages, nil
}

func (s *Service) appendMessage(id string, message Message) error {
	return appendFileMessage(filepath.Join(s.threadDir(id), "messages.jsonl"), message)
}

func (s *Service) writeProposal(id string, proposal *Proposal) error {
	return writeJSONAtomic(filepath.Join(s.threadDir(id), "proposals", proposal.ID+".json"), proposal)
}

func (s *Service) pendingProposal(id string) (*Proposal, error) {
	directory := filepath.Join(s.threadDir(id), "proposals")
	entries, err := os.ReadDir(directory)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	proposals := make([]Proposal, 0)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		contents, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			return nil, err
		}
		var proposal Proposal
		if err := json.Unmarshal(contents, &proposal); err != nil {
			return nil, err
		}
		if proposal.ThreadID != id || proposal.ID+".json" != entry.Name() {
			return nil, fmt.Errorf("Hero Builder proposal identity is invalid")
		}
		if proposal.Status == "pending" {
			proposals = append(proposals, proposal)
		}
	}
	if len(proposals) == 0 {
		return nil, os.ErrNotExist
	}
	sort.Slice(proposals, func(i, j int) bool { return proposals[i].CreatedAt.After(proposals[j].CreatedAt) })
	return &proposals[0], nil
}

func (s *Service) supersedePending(id string) error {
	proposal, err := s.pendingProposal(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	proposal.Status = "superseded"
	return s.writeProposal(id, proposal)
}

func (s *Service) removeThreadDir(id string) error {
	if !validThreadID(id) {
		return fmt.Errorf("invalid Hero Builder thread id %q", id)
	}
	path := s.threadDir(id)
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("Hero Builder thread %q must be a regular directory", id)
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("delete Hero Builder thread: %w", err)
	}
	return syncDir(s.builderRoot())
}

// gcThreads keeps the most recent maxThreads creation threads, removing the
// oldest by updatedAt. The freshly created thread is always kept.
func (s *Service) gcThreads(keepID string) error {
	entries, err := os.ReadDir(s.builderRoot())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	type aged struct {
		id      string
		updated time.Time
	}
	threads := make([]aged, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !validThreadID(entry.Name()) || entry.Name() == keepID {
			continue
		}
		metadata, err := s.readThreadMetadata(entry.Name())
		if err != nil {
			continue
		}
		threads = append(threads, aged{id: entry.Name(), updated: metadata.UpdatedAt})
	}
	sort.Slice(threads, func(i, j int) bool { return threads[i].updated.Before(threads[j].updated) })
	for len(threads)+1 > maxThreads && len(threads) > 0 {
		if err := s.removeThreadDir(threads[0].id); err != nil {
			return err
		}
		threads = threads[1:]
	}
	return nil
}

// validThreadID accepts the uuid shape CreateThread emits and rejects anything
// that could escape the builder root (path separators, dot-names).
func validThreadID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			continue
		}
		return false
	}
	return true
}

func syncDir(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func appendFileMessage(path string, message Message) error {
	contents, err := json.Marshal(message)
	if err != nil {
		return err
	}
	contents = append(contents, '\n')
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(contents); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func writeJSONAtomic(path string, value any) error {
	contents, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	contents = append(contents, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".builder-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(contents); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}
