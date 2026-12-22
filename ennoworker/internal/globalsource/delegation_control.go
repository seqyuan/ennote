package globalsource

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// The delegation kill switch is operational state, not Hero content: it lives
// in agents/heroes/.control/delegation.json, never in hero.md (changing that
// requires publishing a revision, which is not "immediate" and would pollute
// the version history) and never in SQL (V2 Heroes are file entities).
//
// The leading dot keeps .control out of the catalog: objectIDPattern rejects
// it, so ListHeroes, resolution, and revision reads never address it — the
// same exclusion the .archive directory relies on.
//
// A Hero without an entry is enabled at epoch 0: zero migration, and the
// behavior of every Hero written before the switch existed.
const heroControlDirName = ".control"

const heroDelegationControlFileName = "delegation.json"

// HeroDelegationControl is the current switch state for one Hero.
type HeroDelegationControl struct {
	Enabled   bool   `json:"enabled"`
	Epoch     int    `json:"epoch"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

type heroDelegationControlRecord struct {
	Enabled   bool   `json:"enabled"`
	Epoch     int    `json:"epoch"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

type heroDelegationControlFile struct {
	SchemaVersion int                                    `json:"schemaVersion"`
	Heroes        map[string]heroDelegationControlRecord `json:"heroes"`
}

// HeroDelegationControlDir is where operational Hero control state lives.
func (s Store) HeroDelegationControlDir() string {
	return filepath.Join(s.HeroesDir(), heroControlDirName)
}

func (s Store) heroDelegationControlPath() string {
	return filepath.Join(s.HeroDelegationControlDir(), heroDelegationControlFileName)
}

// RequireActiveHero reports whether the handle addresses an active
// (non-archived) Hero object directory. An archived or unknown Hero has no
// switch to flip.
func (s Store) RequireActiveHero(id string) error {
	if !objectIDPattern.MatchString(id) {
		return fmt.Errorf("invalid object id %q", id)
	}
	return requireObjectDir(s.HeroesDir(), id)
}

// HeroDelegationControl reads the current switch state for a handle. A missing
// file or entry means enabled at epoch 0. A corrupt file is an error: the
// admission gate fails closed on it rather than guessing.
func (s Store) HeroDelegationControl(handle string) (HeroDelegationControl, error) {
	if !objectIDPattern.MatchString(handle) {
		return HeroDelegationControl{}, fmt.Errorf("invalid object id %q", handle)
	}
	data, err := readRegular(s.heroDelegationControlPath())
	if os.IsNotExist(err) {
		return HeroDelegationControl{Enabled: true, Epoch: 0}, nil
	}
	if err != nil {
		return HeroDelegationControl{}, err
	}
	var file heroDelegationControlFile
	if err := json.Unmarshal(data, &file); err != nil {
		return HeroDelegationControl{}, fmt.Errorf("parse delegation control: %w", err)
	}
	if file.SchemaVersion != 1 {
		return HeroDelegationControl{}, fmt.Errorf("delegation control schemaVersion must be 1")
	}
	record, ok := file.Heroes[handle]
	if !ok {
		return HeroDelegationControl{Enabled: true, Epoch: 0}, nil
	}
	return HeroDelegationControl{Enabled: record.Enabled, Epoch: record.Epoch, UpdatedAt: record.UpdatedAt}, nil
}

// SetHeroDelegationControl flips the switch for one active Hero and returns the
// resulting state. The epoch increments only on an actual flip: writing the
// same value is idempotent and never invalidates frozen snapshots. The handle
// must exist and be active (an archived Hero has no switch to flip).
//
// The whole file is rewritten under the control-directory lock and an atomic
// replace, so concurrent writers serialize and readers never see a partial
// file.
func (s Store) SetHeroDelegationControl(handle string, enabled bool) (HeroDelegationControl, error) {
	if err := s.RequireActiveHero(handle); err != nil {
		return HeroDelegationControl{}, err
	}
	unlock := lockSource(s.HeroDelegationControlDir())
	defer unlock()
	var file heroDelegationControlFile
	existed := false
	data, err := readRegular(s.heroDelegationControlPath())
	switch {
	case os.IsNotExist(err):
		file = heroDelegationControlFile{SchemaVersion: 1, Heroes: map[string]heroDelegationControlRecord{}}
	case err != nil:
		return HeroDelegationControl{}, err
	default:
		existed = true
		if err := json.Unmarshal(data, &file); err != nil {
			return HeroDelegationControl{}, fmt.Errorf("parse delegation control: %w", err)
		}
		if file.SchemaVersion != 1 {
			return HeroDelegationControl{}, fmt.Errorf("delegation control schemaVersion must be 1")
		}
		if file.Heroes == nil {
			file.Heroes = map[string]heroDelegationControlRecord{}
		}
	}
	record := file.Heroes[handle]
	// A missing entry starts enabled at epoch 0; the first disable is epoch 1.
	if _, existed := file.Heroes[handle]; !existed {
		record.Enabled = true
	}
	if record.Enabled != enabled {
		record.Epoch++
		record.Enabled = enabled
		record.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	file.Heroes[handle] = record
	encoded, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return HeroDelegationControl{}, err
	}
	if err := os.MkdirAll(s.HeroDelegationControlDir(), 0o755); err != nil {
		return HeroDelegationControl{}, err
	}
	// The control lock serializes writers, so the existence observed above is
	// stable: create-only on the first write, replace afterwards.
	if err := atomicWrite(s.heroDelegationControlPath(), append(encoded, '\n'), !existed); err != nil {
		return HeroDelegationControl{}, err
	}
	if err := syncDirectory(s.HeroDelegationControlDir()); err != nil {
		return HeroDelegationControl{}, err
	}
	return HeroDelegationControl{Enabled: record.Enabled, Epoch: record.Epoch, UpdatedAt: record.UpdatedAt}, nil
}
