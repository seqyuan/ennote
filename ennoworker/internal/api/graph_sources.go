package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/graphbuilder"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

type globalGraphSummary struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Path          string `json:"path"`
	Digest        string `json:"digest,omitempty"`
	Error         string `json:"error,omitempty"`
	LatestVersion int    `json:"latestVersion"`
}

// globalGraphDetail is the detail projection of one Graph object.
type globalGraphDetail struct {
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	Path          string                 `json:"path"`
	Digest        string                 `json:"digest"`
	LatestVersion int                    `json:"latestVersion"`
	Definition    *domain.FlowDefinition `json:"definition,omitempty"`
	// HeroDigests is the draft digest of each Graph-local Hero the definition
	// references. The definition digest cannot speak for them: a Hero's body lives
	// in its own file, so editing a Hero changes what a Run would do without
	// changing the Graph definition at all.
	HeroDigests map[string]string `json:"heroDigests,omitempty"`
}

// graphDefinitionDetailFor builds the detail response for a definition-shaped
// draft. The caller supplies the digest it just computed; latestVersion always
// comes from the published revisions so create, read and update agree.
func (s *Server) graphDefinitionDetailFor(sources *globalsource.Store, definition *domain.FlowDefinition, digest string) globalGraphDetail {
	detail := globalGraphDetail{
		ID: definition.ID, Name: definition.Name, Digest: digest, Definition: definition,
		Path: sources.GraphsDir() + "/" + definition.ID + "/graph.yaml",
	}
	if revisions, err := sources.ListGraphRevisions(definition.ID); err == nil && len(revisions) > 0 {
		detail.LatestVersion = revisions[len(revisions)-1].Version
	}
	if digests, err := sources.GraphHeroDigests(definition); err == nil && len(digests) > 0 {
		detail.HeroDigests = digests
	}
	return detail
}

func (s *Server) sourceStore(w http.ResponseWriter, r *http.Request) *globalsource.Store {
	if s.GlobalSources == nil {
		writeError(w, r, http.StatusServiceUnavailable, "global_sources_unavailable", "global source store is unavailable", true)
		return nil
	}
	return s.GlobalSources
}

func (s *Server) listGlobalGraphs(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	// ?archived=1 reads the archive instead of the active catalog. The two are
	// separate rows of the same shape, so the client renders an archived Graph
	// exactly like an active one and only the actions differ.
	list := sources.ListGraphs
	if r.URL.Query().Get("archived") == "1" || r.URL.Query().Get("archived") == "true" {
		list = sources.ListArchivedGraphs
	}
	entries, err := list()
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "graph_catalog_failed", err.Error(), true)
		return
	}
	globalsource.SortGraphEntries(entries)
	result := make([]globalGraphSummary, 0, len(entries))
	for _, entry := range entries {
		summary := globalGraphSummary{
			ID: entry.ID, Name: entry.Name, Path: entry.Path, Digest: entry.Digest, Error: entry.Error,
		}
		if revisions, revisionErr := sources.ListGraphRevisions(entry.ID); revisionErr == nil && len(revisions) > 0 {
			summary.LatestVersion = revisions[len(revisions)-1].Version
		}
		result = append(result, summary)
	}
	writeData(w, http.StatusOK, result)
}

func (s *Server) createGlobalGraph(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	var body struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	definition, digest, err := sources.CreateGraphDefinition(body.ID, body.Name)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "graph_create_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusCreated, s.graphDefinitionDetailFor(sources, definition, digest))
}

// archiveGlobalGraph moves a Graph out of the active catalog. Runs that already
// started keep the definition they froze, so nothing about them changes here. A
// binding that still points at the Graph loses access until it is restored.
func (s *Server) archiveGlobalGraph(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("graphID")
	if err := sources.ArchiveGraph(id); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "graph_not_found", err.Error(), false)
			return
		}
		writeError(w, r, http.StatusConflict, "graph_archive_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, map[string]any{"graphId": id, "archived": true})
}

// restoreGlobalGraph moves an archived Graph back into the active catalog.
func (s *Server) restoreGlobalGraph(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("graphID")
	if err := sources.RestoreGraph(id); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "graph_not_found", err.Error(), false)
			return
		}
		writeError(w, r, http.StatusConflict, "graph_restore_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, map[string]any{"graphId": id, "archived": false})
}

// deleteGlobalGraph removes an archived Graph for good. It refuses an active one
// (permanent delete goes through the archive) and one a Project binding still
// references, so a delete cannot orphan a binding that a Run would resolve.
func (s *Server) deleteGlobalGraph(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("graphID")
	if s.Projects != nil && s.Projects.Files != nil {
		if refs, err := s.Projects.Files.BindingsByGraph(id); err == nil && len(refs) > 0 {
			projects := make([]string, 0, len(refs))
			for _, ref := range refs {
				projects = append(projects, ref.ProjectID)
			}
			writeError(w, r, http.StatusConflict, "graph_delete_blocked",
				"Graph "+id+" is still bound to Projects: "+strings.Join(projects, ", ")+". Remove the bindings before deleting it.", false)
			return
		}
	}
	if err := sources.DeleteArchivedGraph(id); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusConflict, "graph_not_archived",
				"Graph "+id+" is not in the archive: archive it before deleting it permanently", false)
			return
		}
		writeError(w, r, http.StatusInternalServerError, "graph_delete_failed", err.Error(), false)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getGlobalGraph reads the definition-shaped graph.yaml the object holds.
func (s *Server) getGlobalGraph(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("graphID")
	definition, digest, err := sources.ReadGraphDefinition(id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "graph_not_found", "graph not found", false)
		return
	}
	writeData(w, http.StatusOK, s.graphDefinitionDetailFor(sources, definition, digest))
}

// publishGlobalGraph validates the draft with the flow validator and writes one
// immutable revision.
func (s *Server) publishGlobalGraph(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("graphID")
	definition, _, err := sources.ReadGraphDefinition(id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "graph_not_found", "graph not found", false)
		return
	}
	if strings.TrimSpace(definition.Name) == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "graph_name_required",
			"graph.yaml must declare a name before it can be published", false)
		return
	}
	if s.Models == nil {
		writeError(w, r, http.StatusServiceUnavailable, "flow_validation_unavailable", "model catalog is unavailable", true)
		return
	}
	validator := store.NewFlowValidator(store.FlowPublishOptions{
		FlowID:                  id,
		Sources:                 sources,
		Models:                  s.Models,
		SkillCatalog:            s.SkillCatalog,
		CheckAllowlist:          s.CheckAllowlist,
		CheckAllowlistAllowsAll: s.CheckAllowlistAllowsAll,
	})
	result := validator.Validate(r.Context(), definition)
	if !result.Valid {
		messages := make([]string, 0, len(result.Diagnostics))
		for _, diagnostic := range result.Diagnostics {
			messages = append(messages, diagnostic.Code+": "+diagnostic.Message)
		}
		writeError(w, r, http.StatusUnprocessableEntity, "flow_validation_failed",
			strings.Join(messages, "; "), false)
		return
	}
	revision, err := sources.PublishGraphRevision(id)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "graph_publish_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusCreated, revision)
}

// checkGlobalGraphPublish runs the same validator POST publish runs, but writes
// nothing: it answers "would publish succeed right now" so the editor can show
// the verdict before the reader commits to a revision.
func (s *Server) checkGlobalGraphPublish(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	id := r.PathValue("graphID")
	definition, _, err := sources.ReadGraphDefinition(id)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "graph_not_found", "graph not found", false)
		return
	}
	if strings.TrimSpace(definition.Name) == "" {
		writeData(w, http.StatusOK, &agentflow.ValidationResult{
			Valid: false,
			Diagnostics: []agentflow.ValidationDiagnostic{{
				Code: "graph_name_required", Message: "graph.yaml must declare a name before it can be published",
			}},
		})
		return
	}
	if s.Models == nil {
		writeError(w, r, http.StatusServiceUnavailable, "flow_validation_unavailable", "model catalog is unavailable", true)
		return
	}
	validator := store.NewFlowValidator(store.FlowPublishOptions{
		FlowID:                  id,
		Sources:                 sources,
		Models:                  s.Models,
		SkillCatalog:            s.SkillCatalog,
		CheckAllowlist:          s.CheckAllowlist,
		CheckAllowlistAllowsAll: s.CheckAllowlistAllowsAll,
	})
	result := validator.Validate(r.Context(), definition)
	writeData(w, http.StatusOK, result)
}

func (s *Server) listGlobalGraphVersions(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	revisions, err := sources.ListGraphRevisions(r.PathValue("graphID"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, "graph_not_found", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, revisions)
}

func (s *Server) runGlobalGraph(w http.ResponseWriter, r *http.Request) {
	if s.GraphRuns == nil {
		writeError(w, r, http.StatusServiceUnavailable, "graph_runner_unavailable", "Graph runner is unavailable", true)
		return
	}
	var body struct {
		SessionID string         `json:"sessionId"`
		Version   int            `json:"version,omitempty"`
		Inputs    map[string]any `json:"inputs"`
		Vars      map[string]any `json:"vars"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.SessionID == "" {
		writeError(w, r, http.StatusBadRequest, "session_required", "sessionId is required", false)
		return
	}
	session, err := s.Sessions.FindByID(r.Context(), body.SessionID)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "session_not_found", "session not found", false)
		return
	}
	run, err := s.GraphRuns.Start(r.Context(), session.ProjectID, r.PathValue("graphID"), body.Version,
		body.SessionID, body.Inputs, body.Vars)
	if err != nil {
		// Surface the starter's binding errors with their own codes instead of
		// flattening every failure into graph_run_failed.
		switch code := domain.ErrorCodeOf(err); code {
		case domain.ErrorGraphBindingRequired, domain.ErrorGraphBindingDisabled,
			domain.ErrorGraphBindingRevisionMissing, domain.ErrorGraphBindingRevisionMismatch:
			writeError(w, r, http.StatusUnprocessableEntity, string(code), err.Error(), false)
		default:
			writeError(w, r, http.StatusUnprocessableEntity, "graph_run_failed", err.Error(), false)
		}
		return
	}
	writeData(w, http.StatusCreated, run)
}

// listGraphBindings answers "which Projects would run this Graph, and at which
// revision". The editor needs it to say what a Publish actually reaches: a draft
// is never what runs, a published revision is only runnable where it is bound, and
// a binding can be disabled or pinned to an older version.
func (s *Server) listGraphBindings(w http.ResponseWriter, r *http.Request) {
	if s.Projects == nil || s.Projects.Files == nil {
		writeError(w, r, http.StatusServiceUnavailable, "project_store_unavailable", "project store is unavailable", true)
		return
	}
	if s.sourceStore(w, r) == nil {
		return
	}
	refs, err := s.Projects.Files.BindingsByGraph(r.PathValue("graphID"))
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "project_bindings_failed", err.Error(), true)
		return
	}
	writeData(w, http.StatusOK, refs)
}

func (s *Server) updateGlobalGraph(w http.ResponseWriter, r *http.Request) {
	sources := s.sourceStore(w, r)
	if sources == nil {
		return
	}
	var body struct {
		ExpectedDigest string                  `json:"expectedDigest"`
		Name           *string                 `json:"name"`
		Description    *string                 `json:"description"`
		Parallelism    *domain.FlowParallelism `json:"parallelism"`
		Task           *struct {
			ID    string           `json:"id"`
			Value *domain.FlowTask `json:"value"`
		} `json:"task"`
		Dependencies *struct {
			TaskID  string   `json:"taskId"`
			Depends []string `json:"depends"`
		} `json:"dependencies"`
		// LocalHero creates the Graph-private Hero draft this mutation refers to,
		// in the same write. It is what makes "Add Task (new local Hero)" a single
		// step instead of a Task pointing at a hero.md nobody wrote.
		LocalHero *heroesource.Document `json:"localHero"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Name == nil && body.Description == nil && body.Parallelism == nil && body.Task == nil && body.Dependencies == nil && body.LocalHero == nil {
		writeError(w, r, http.StatusBadRequest, "graph_mutation_required", "at least one semantic Graph change is required", false)
		return
	}
	if err := validateLocalHeroMutation(body.LocalHero, body.Task); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "graph_invalid", err.Error(), false)
		return
	}
	_, definition, digest, err := sources.MutateGraphWithLocalHero(r.PathValue("graphID"), body.ExpectedDigest, body.LocalHero, func(definition *domain.FlowDefinition) error {
		// Refuse before the rewrite. The editor saves by rewriting graph.yaml from
		// the parsed definition, which silently deletes the task keys the lenient
		// parser dropped; publish would then succeed *without* the clause.
		if err := graphbuilder.UnknownTaskKeys(definition); err != nil {
			return err
		}
		if body.Name != nil {
			definition.Name = strings.TrimSpace(*body.Name)
		}
		if body.Description != nil {
			definition.Description = strings.TrimSpace(*body.Description)
		}
		if body.Parallelism != nil {
			if err := validateParallelismMutation(body.Parallelism); err != nil {
				return err
			}
			definition.Parallelism = body.Parallelism
		}
		if body.Task != nil {
			if body.Task.Value == nil {
				delete(definition.Tasks, body.Task.ID)
				for id, task := range definition.Tasks {
					task.Depends = pruneTaskDependency(task.Depends, body.Task.ID)
					definition.Tasks[id] = task
				}
			} else {
				definition.Tasks[body.Task.ID] = *body.Task.Value
			}
		}
		if body.Dependencies != nil {
			if _, ok := definition.Tasks[body.Dependencies.TaskID]; !ok {
				return fmt.Errorf("Task %q does not exist", body.Dependencies.TaskID)
			}
			task := definition.Tasks[body.Dependencies.TaskID]
			task.Depends = append([]string{}, body.Dependencies.Depends...)
			definition.Tasks[body.Dependencies.TaskID] = task
		}
		return nil
	})
	if errors.Is(err, globalsource.ErrConflict) {
		writeError(w, r, http.StatusConflict, "source_digest_conflict", "graph.yaml changed since it was loaded; reload before saving", false)
		return
	}
	if writeUnknownTaskFieldError(w, r, err) {
		return
	}
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "graph_invalid", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, s.graphDefinitionDetailFor(sources, definition, digest))
}

// validateParallelismMutation refuses an out-of-range dispatch ceiling or an
// unknown isolation mode before the rewrite. The writes-scope and fan-out
// checks that isolation also requires depend on the whole task set and stay at
// publish time; this is the cheap shape gate the editor can rely on.
func validateParallelismMutation(p *domain.FlowParallelism) error {
	if p.Max < 1 || p.Max > domain.MaxFlowParallelismMax {
		return fmt.Errorf("parallelism.max must be 1..%d", domain.MaxFlowParallelismMax)
	}
	switch p.Isolation {
	case "", domain.FlowIsolationWorktree:
		return nil
	default:
		return fmt.Errorf("parallelism.isolation must be %q or empty", domain.FlowIsolationWorktree)
	}
}

// validateLocalHeroMutation keeps the Hero payload and the Task mutation in the
// one relation the Worker can honour: the Task being created references exactly
// the Hero being created. A payload that merely accompanies some other change
// would leave either an orphan Hero or a dangling local/ reference.
func validateLocalHeroMutation(hero *heroesource.Document, task *struct {
	ID    string           `json:"id"`
	Value *domain.FlowTask `json:"value"`
}) error {
	if hero == nil {
		return nil
	}
	if task == nil {
		return errors.New("localHero requires the task mutation that references it")
	}
	if task.Value == nil {
		return errors.New("localHero cannot accompany a task deletion")
	}
	if strings.TrimSpace(task.Value.Hero) != "local/"+hero.Handle {
		return fmt.Errorf("the task must reference the local Hero it creates: local/%s", hero.Handle)
	}
	return nil
}

// writeUnknownTaskFieldError answers a save refused because the draft on disk
// carries task keys this Worker does not know. Both save paths use it, so the
// editor and the Graph Builder apply answer the same code and message for the
// same state of graph.yaml; it reports whether it wrote the response.
func writeUnknownTaskFieldError(w http.ResponseWriter, r *http.Request, err error) bool {
	var unknown *graphbuilder.UnknownTaskKeysError
	if !errors.As(err, &unknown) {
		return false
	}
	message := unknown.Error() + "; fix the key in agents/graphs/" + r.PathValue("graphID") + "/graph.yaml, " +
		"then reload this Graph (the editor rewrites the file from the parsed definition)"
	writeError(w, r, http.StatusUnprocessableEntity, "graph_unknown_task_field", message, false)
	return true
}

// pruneTaskDependency removes one task id from a dependency list, preserving a
// non-nil empty slice so a task whose dependencies emptied still encodes as [].
func pruneTaskDependency(depends []string, taskID string) []string {
	filtered := depends[:0]
	for _, dependency := range depends {
		if dependency != taskID {
			filtered = append(filtered, dependency)
		}
	}
	return filtered
}

// GraphRunStarter starts one file-native Graph Run. graphrun.Service implements
// it; tests stub it to assert routing.
type GraphRunStarter interface {
	Start(ctx context.Context, projectID, graphID string, version int, sessionID string,
		inputs, vars map[string]any) (*domain.RunAgentFlow, error)
}
