package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

type globalHeroSummary struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Digest string `json:"digest,omitempty"`
	Error  string `json:"error,omitempty"`
}

type globalHeroDetail struct {
	ID       string                `json:"id"`
	Name     string                `json:"name"`
	Path     string                `json:"path"`
	Digest   string                `json:"digest"`
	Document *heroesource.Document `json:"document"`
}

// errHeroValidationUnavailable reports that the Hero publish could not be
// validated because a dependency the Worker needs is missing, which is a 503
// and not the author's 422.
var errHeroValidationUnavailable = errors.New("hero validation is unavailable")

// heroNeedsSkillCatalog reports whether any Skill binding must resolve through
// the live global catalog. A global Hero has no graph-local Skills, so a
// local/<id> binding is rejected as a structural error before this is
// consulted.
func heroNeedsSkillCatalog(document *heroesource.Document) bool {
	for _, skill := range document.Skills {
		if !strings.HasPrefix(skill.ID, "local/") {
			return true
		}
	}
	return false
}

// validateHeroPublish runs the checks that belong at publish, not save: a
// read-only Hero must not carry a mutation tool, a report contract must not
// demand an artifact that authority makes impossible, and every Skill binding
// must resolve through the same resolver Graph publish uses.
func (s *Server) validateHeroPublish(r *http.Request, document *heroesource.Document) error {
	return validateHeroPublishDocument(r.Context(), s.GlobalSources, s.Models, s.SkillCatalog, document)
}

// validateHeroPublishDocument is the publish rule set, free of *http.Request so
// the Hero Builder can report the same verdict a publish would reach. It returns
// errHeroValidationUnavailable when a dependency the check needs is missing,
// which a caller surfaces as "unavailable" rather than "no problems".
func validateHeroPublishDocument(ctx context.Context, sources *globalsource.Store, models *store.ModelRepo, skillCatalog func() map[string]string, document *heroesource.Document) error {
	if document.Authority == domain.HeroAuthorityReadOnly {
		for _, tool := range document.AllowedTools {
			if domain.HeroToolRequiresMutation(tool) {
				return fmt.Errorf("read-only Hero cannot include mutation tool %q", tool)
			}
		}
		// The same rule read forwards: publish_artifact is a mutation tool, so a
		// read-only Hero can never call it, and a report contract that REQUIRES an
		// artifact can therefore never be satisfied by this Hero's own Run. The
		// request is coherent on paper and impossible in practice: every Run would
		// do its work and then fail with report_contract_violation. Refuse the
		// contradiction here, next to the rule that creates it, instead of letting
		// the Hero publish and failing at Run time.
		if contract := document.ReportContract; contract != nil && contract.RequireArtifacts {
			return fmt.Errorf("Hero %q requires an artifact (reportContract.requireArtifacts) but its authority is read_only, "+
				"which forbids publish_artifact: its Runs can never satisfy the contract and would fail report_contract_violation",
				document.Handle)
		}
	}

	// A global Hero has no owning Graph directory, so a graph-local Skill can
	// never resolve. Reject it as a structural error independent of the catalog.
	for _, skill := range document.Skills {
		if strings.HasPrefix(skill.ID, "local/") {
			return fmt.Errorf("global Hero cannot reference graph-local Skill %q", skill.ID)
		}
	}
	if skillCatalog == nil && heroNeedsSkillCatalog(document) {
		return fmt.Errorf("%w: the Skill catalog is missing, so Skill references cannot be resolved",
			errHeroValidationUnavailable)
	}

	// Skill resolution goes through the same resolver Graph publish uses, so
	// local/<id> and global/<id> mean one thing across both formats. FlowID is
	// empty because a global Hero has no owning Graph.
	resolver := store.NewFlowValidator(store.FlowPublishOptions{
		FlowID: "", Sources: sources, Models: models, SkillCatalog: skillCatalog,
	}).Resolver
	for _, skill := range document.Skills {
		if !resolver.KnownSkill(ctx, skill.ID) {
			return fmt.Errorf("Hero references unknown skill %q", skill.ID)
		}
	}
	return nil
}

func (s *Server) listGlobalHeroes(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	// ?archived=1 reads the archive instead of the active catalog. The two are
	// separate rows of the same shape, so the client renders an archived Hero
	// exactly like an active one and only the actions differ.
	list := sources.ListHeroes
	if r.URL.Query().Get("archived") == "1" || r.URL.Query().Get("archived") == "true" {
		list = sources.ListArchivedHeroes
	}
	entries, err := list()
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "hero_catalog_failed", err.Error(), true)
		return
	}
	globalsource.SortHeroEntries(entries)
	result := make([]globalHeroSummary, 0, len(entries))
	for _, entry := range entries {
		result = append(result, globalHeroSummary{ID: entry.ID, Name: entry.Name, Path: entry.Path, Digest: entry.Digest, Error: entry.Error})
	}
	writeData(w, http.StatusOK, result)
}

func (s *Server) createGlobalHero(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	var body struct {
		Document *heroesource.Document `json:"document"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Document == nil {
		writeError(w, r, http.StatusBadRequest, "hero_document_required", "Hero document is required", false)
		return
	}
	if err := heroesource.ValidateForWrite(body.Document); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "hero_validation_failed", err.Error(), false)
		return
	}
	document, digest, err := sources.CreateHero(body.Document)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "hero_create_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusCreated, globalHeroDetail{ID: document.Handle, Name: document.Name, Path: sources.HeroesDir() + "/" + document.Handle + "/hero.md", Digest: digest, Document: document})
}

func (s *Server) getGlobalHero(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("heroID")
	document, digest, err := sources.ReadHero(id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "hero_not_found", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, globalHeroDetail{ID: id, Name: document.Name, Path: sources.HeroesDir() + "/" + id + "/hero.md", Digest: digest, Document: document})
}

// archiveGlobalHero moves a global Hero out of the active catalog. Runs that
// already started keep the configuration they froze, so nothing about them
// changes here.
func (s *Server) archiveGlobalHero(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("heroID")
	if err := sources.ArchiveHero(id); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "hero_not_found", err.Error(), false)
			return
		}
		writeError(w, r, http.StatusConflict, "hero_archive_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, map[string]any{"heroId": id, "archived": true})
}

// restoreGlobalHero moves an archived Hero back into the active catalog.
func (s *Server) restoreGlobalHero(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("heroID")
	if err := sources.RestoreHero(id); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "hero_not_found", err.Error(), false)
			return
		}
		writeError(w, r, http.StatusConflict, "hero_restore_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, map[string]any{"heroId": id, "archived": false})
}

// getHeroDelegation reports the delegation kill-switch state for one global
// Hero, plus how many delegated children are still non-terminal. The count is
// informational: cancelling running children goes through the existing group
// cancel endpoint, not the switch.
func (s *Server) getHeroDelegation(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("heroID")
	if err := sources.RequireActiveHero(id); err != nil {
		writeError(w, r, http.StatusNotFound, "hero_not_found", err.Error(), false)
		return
	}
	control, err := sources.HeroDelegationControl(id)
	if err != nil {
		writeError(w, r, http.StatusConflict, "hero_delegation_control_failed", err.Error(), false)
		return
	}
	active := 0
	if s.Delegations != nil {
		active, err = s.Delegations.ActiveDelegationItemCount(r.Context(), id)
		if err != nil {
			writeInternal(w, r, err)
			return
		}
	}
	writeData(w, http.StatusOK, map[string]any{
		"heroId": id, "enabled": control.Enabled, "epoch": control.Epoch,
		"activeDelegationItems": active,
	})
}

// setHeroDelegation flips the delegation kill switch. Disabling immediately
// blocks new delegated children (including parents holding an older frozen
// snapshot); re-enabling bumps the epoch so only snapshots frozen afterwards
// are admitted again. Direct @hero invocation is unaffected: the switch governs
// Host-initiated private delegation only.
func (s *Server) setHeroDelegation(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("heroID")
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Enabled == nil {
		writeError(w, r, http.StatusUnprocessableEntity, "hero_delegation_control_invalid",
			"enabled (boolean) is required", false)
		return
	}
	control, err := sources.SetHeroDelegationControl(id, *body.Enabled)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "hero_not_found", err.Error(), false)
			return
		}
		writeError(w, r, http.StatusConflict, "hero_delegation_control_failed", err.Error(), false)
		return
	}
	active := 0
	if s.Delegations != nil {
		active, err = s.Delegations.ActiveDelegationItemCount(r.Context(), id)
		if err != nil {
			writeInternal(w, r, err)
			return
		}
	}
	writeData(w, http.StatusOK, map[string]any{
		"heroId": id, "enabled": control.Enabled, "epoch": control.Epoch,
		"activeDelegationItems": active,
	})
}

// deleteGlobalHero removes an archived Hero for good. It refuses an active one: a
// permanent delete goes through the archive, so a mis-click cannot destroy a
// Hero that is still in use.
func (s *Server) deleteGlobalHero(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("heroID")
	if err := sources.DeleteArchivedHero(id); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusConflict, "hero_not_archived",
				"Hero "+id+" is not in the archive: archive it before deleting it permanently", false)
			return
		}
		writeError(w, r, http.StatusInternalServerError, "hero_delete_failed", err.Error(), false)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) publishGlobalHero(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	document, _, err := sources.ReadHero(r.PathValue("heroID"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, "hero_not_found", err.Error(), false)
		return
	}
	// Validation runs on this unlocked read, and PublishHeroRevision re-reads under
	// the per-object lock, so a write landing between the two could freeze a
	// document that was never validated. The gap fails closed at Run start rather
	// than corrupting a revision; see the same note in publishGlobalGraph.
	if err := heroesource.ValidateForWrite(document); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "hero_validation_failed", err.Error(), false)
		return
	}
	if s.Models != nil {
		refs := append([]string{document.Model.Ref}, document.Model.Fallbacks...)
		for _, ref := range refs {
			if _, err := s.Models.ResolvePortableRef(r.Context(), ref); err != nil {
				writeError(w, r, http.StatusUnprocessableEntity, "hero_validation_failed", err.Error(), false)
				return
			}
		}
	}
	if err := s.validateHeroPublish(r, document); err != nil {
		if errors.Is(err, errHeroValidationUnavailable) {
			writeError(w, r, http.StatusServiceUnavailable, "hero_validation_unavailable", err.Error(), true)
			return
		}
		writeError(w, r, http.StatusUnprocessableEntity, "hero_publish_failed", err.Error(), false)
		return
	}
	// V2: publishing a global Hero is a pure file operation (immutable
	// revision). The legacy SQL Hero repo was removed.
	revision, err := sources.PublishHeroRevision(document.Handle)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "hero_publish_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusCreated, map[string]any{"heroId": document.Handle, "revision": revision, "version": revision.Version})
}

func (s *Server) listGlobalHeroRevisions(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	revisions, err := sources.ListHeroRevisions(r.PathValue("heroID"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, "hero_revisions_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, revisions)
}

// exportGlobalHeroRevisionSource serves the stored hero.md bytes of one
// published revision. The body is a JSON envelope (the contract sample
// mechanism only records JSON responses); the client downloads `source` as a
// markdown file. The digest is the revision's normalized-document digest:
// re-verification is Parse -> SourceDigest, not a bare checksum of the bytes.
func (s *Server) exportGlobalHeroRevisionSource(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("heroID")
	revisionID := r.PathValue("revisionID")
	contents, revision, err := sources.ReadHeroRevisionSource(id, revisionID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "hero_revision_not_found", err.Error(), false)
			return
		}
		writeError(w, r, http.StatusConflict, "hero_export_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, map[string]any{
		"handle": id, "revisionId": revision.ID(), "digest": revision.Digest,
		"filename": "hero.md", "source": string(contents),
	})
}

// getResolvedGlobalHero dumps the final effective Hero for a bare handle: the
// latest published revision plus its audit source (design 六 P1). Unlike the
// draft endpoint it never returns unpublished hero.md content.
func (s *Server) getResolvedGlobalHero(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	resolved, err := sources.ResolveHero(r.PathValue("heroID"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, "hero_not_found", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, map[string]any{
		"heroId":   resolved.Document.Handle,
		"source":   resolved.Source,
		"revision": resolved.Revision,
		"document": resolved.Document,
	})
}

func (s *Server) updateGlobalHero(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	var body struct {
		ExpectedDigest string                `json:"expectedDigest"`
		Document       *heroesource.Document `json:"document"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Document == nil {
		writeError(w, r, http.StatusBadRequest, "hero_document_required", "Hero document is required", false)
		return
	}
	if err := heroesource.ValidateForWrite(body.Document); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "hero_validation_failed", err.Error(), false)
		return
	}
	document, digest, err := sources.UpdateHero(r.PathValue("heroID"), body.ExpectedDigest, func(current *heroesource.Document) error {
		*current = *body.Document
		return nil
	})
	if errors.Is(err, globalsource.ErrConflict) {
		writeError(w, r, http.StatusConflict, "source_digest_conflict", "hero.md changed since it was loaded; reload before saving", false)
		return
	}
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "hero_invalid", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, globalHeroDetail{ID: document.Handle, Name: document.Name, Path: sources.HeroesDir() + "/" + document.Handle + "/hero.md", Digest: digest, Document: document})
}
