package api

import (
	"context"
	"errors"
	"net/http"
	"os"

	"github.com/seqyuan/ennote/ennoworker/internal/herobuilder"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
)

func (s *Server) heroBuilderService(w http.ResponseWriter, r *http.Request) *herobuilder.Service {
	if s.HeroBuilder == nil {
		writeError(w, r, http.StatusServiceUnavailable, "hero_builder_unavailable", "Hero Builder is unavailable", true)
		return nil
	}
	return s.HeroBuilder
}

func (s *Server) createHeroBuilderThread(w http.ResponseWriter, r *http.Request) {
	service := s.heroBuilderService(w, r)
	if service == nil {
		return
	}
	thread, err := service.CreateThread(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "hero_builder_create_failed", err.Error(), true)
		return
	}
	writeData(w, http.StatusCreated, thread)
}

func (s *Server) getHeroBuilderThread(w http.ResponseWriter, r *http.Request) {
	service := s.heroBuilderService(w, r)
	if service == nil {
		return
	}
	thread, err := service.GetThread(r.Context(), r.PathValue("threadID"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "hero_builder_thread_not_found", err.Error(), false)
			return
		}
		writeError(w, r, http.StatusInternalServerError, "hero_builder_load_failed", err.Error(), true)
		return
	}
	writeData(w, http.StatusOK, thread)
}

func (s *Server) sendHeroBuilderMessage(w http.ResponseWriter, r *http.Request) {
	service := s.heroBuilderService(w, r)
	if service == nil {
		return
	}
	var body struct {
		ModelProfileID  string                `json:"modelProfileId"`
		Instruction     string                `json:"instruction"`
		CurrentDocument *heroesource.Document `json:"currentDocument"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	thread, err := service.Send(r.Context(), r.PathValue("threadID"), body.ModelProfileID, body.Instruction, body.CurrentDocument)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "hero_builder_thread_not_found", err.Error(), false)
			return
		}
		writeError(w, r, http.StatusUnprocessableEntity, "hero_builder_failed", err.Error(), false)
		return
	}
	writeData(w, http.StatusCreated, thread)
}

func (s *Server) deleteHeroBuilderThread(w http.ResponseWriter, r *http.Request) {
	service := s.heroBuilderService(w, r)
	if service == nil {
		return
	}
	if err := service.DeleteThread(r.Context(), r.PathValue("threadID")); err != nil {
		writeError(w, r, http.StatusInternalServerError, "hero_builder_delete_failed", err.Error(), true)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// HeroBuilderPublishReport reports the publish verdict for a draft using the same
// rules publishGlobalHero runs. It never gates Continue; a dependency that cannot
// run is reported as "unavailable" rather than an empty list that would read as
// "publish will succeed". Wired into herobuilder.Service.PublishReport.
func (s *Server) HeroBuilderPublishReport(ctx context.Context, document *heroesource.Document) ([]herobuilder.Diagnostic, string) {
	if s.Models != nil {
		refs := append([]string{document.Model.Ref}, document.Model.Fallbacks...)
		for _, ref := range refs {
			if _, err := s.Models.ResolvePortableRef(ctx, ref); err != nil {
				return []herobuilder.Diagnostic{{Code: "publish_model_unresolved", Field: "model.ref", Message: err.Error()}}, ""
			}
		}
	}
	if err := validateHeroPublishDocument(ctx, s.GlobalSources, s.Models, s.SkillCatalog, document); err != nil {
		if errors.Is(err, errHeroValidationUnavailable) {
			return nil, err.Error()
		}
		return []herobuilder.Diagnostic{{Code: "publish_blocked", Message: err.Error()}}, ""
	}
	return nil, ""
}
