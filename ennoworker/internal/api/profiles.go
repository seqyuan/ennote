package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/modelcatalog"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
)

// registerProfileRoutes mounts the provider/model/policy profile CRUD surface.
// The discover-models and test routes stay in routes() with their handlers in
// provider_models.go.
func (s *Server) registerProfileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/provider-profiles", s.listProviderProfiles)
	mux.HandleFunc("POST /v1/provider-profiles", s.createProviderProfile)
	mux.HandleFunc("PUT /v1/provider-profiles/{providerID}", s.updateProviderProfile)
	mux.HandleFunc("DELETE /v1/provider-profiles/{providerID}", s.deleteProviderProfile)
	mux.HandleFunc("GET /v1/model-profiles", s.listModelProfiles)
	mux.HandleFunc("POST /v1/model-profiles", s.createModelProfile)
	mux.HandleFunc("PUT /v1/model-profiles/{modelID}", s.updateModelProfile)
	mux.HandleFunc("PUT /v1/model-profiles/{modelID}/default", s.setDefaultModelProfile)
	mux.HandleFunc("DELETE /v1/model-profiles/{modelID}", s.deleteModelProfile)
	mux.HandleFunc("GET /v1/policy-profiles", s.listPolicyProfiles)
	mux.HandleFunc("POST /v1/policy-profiles", s.createPolicyProfile)
	mux.HandleFunc("PUT /v1/policy-profiles/{policyID}/default", s.setDefaultPolicyProfile)
	mux.HandleFunc("DELETE /v1/policy-profiles/{policyID}", s.deactivatePolicyProfile)
}

// directoryProviderType maps a catalog wire protocol to the profile provider
// type the Models tab's editor offers.
func directoryProviderType(api string) domain.ProviderType {
	switch api {
	case "anthropic-messages":
		return domain.ProviderAnthropic
	default:
		return domain.ProviderOpenAICompatible
	}
}

// listProviderProfiles returns the configured provider profiles joined with
// the built-in provider directory: every catalog provider that has no profile
// yet renders as an unconfigured directory row (dsh's dormant provider), so
// the Models tab can offer it for adoption without the user declaring it from
// scratch. A stored profile always overrides its directory entry.
func (s *Server) listProviderProfiles(w http.ResponseWriter, r *http.Request) {
	profiles, err := s.Providers.List(r.Context())
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	configured := make(map[string]bool, len(profiles))
	for index := range profiles {
		configured[profiles[index].ID] = true
		profiles[index].CredentialConfigured = profiles[index].CredentialConfigured || profiles[index].APIKey != ""
		profiles[index].APIKey = ""
		// A stored catalog-known provider keeps its console link so the key can
		// be rotated from the same affordance as a dormant directory row.
		if keyURL, ok := modelcatalog.ProviderKeyURL(profiles[index].ID); ok {
			profiles[index].KeyURL = keyURL
		}
	}
	for _, key := range modelcatalog.ProviderKeys() {
		if configured[key] {
			continue
		}
		profiles = append(profiles, directoryProfile(key))
	}
	writeData(w, http.StatusOK, profiles)
}

// directoryProfile synthesizes the provider row the Models tab shows for a
// catalog provider that has no stored profile yet: the catalog's display
// name, protocol, and default endpoint, with no credential and no custom
// model list (which is what makes the catalog's models serve as defaults).
func directoryProfile(key string) domain.ProviderProfile {
	name, _ := modelcatalog.ProviderDefaultName(key)
	api, _ := modelcatalog.ProviderDefaultAPI(key)
	baseURL, _ := modelcatalog.ProviderDefaultBaseURL(key)
	keyURL, _ := modelcatalog.ProviderKeyURL(key)
	return domain.ProviderProfile{
		ID:                   key,
		Name:                 name,
		ProviderType:         directoryProviderType(api),
		API:                  api,
		BaseURL:              baseURL,
		KeyURL:               keyURL,
		CredentialConfigured: false,
		Status:               "active",
		Custom:               false,
		Directory:            true,
		ModelsCustomized:     false,
	}
}

func (s *Server) createProviderProfile(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name         string              `json:"name"`
		Key          string              `json:"key"`
		ProviderType domain.ProviderType `json:"providerType"`
		BaseURL      string              `json:"baseUrl"`
		APIKey       string              `json:"apiKey"`
		Proxy        string              `json:"proxy"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	// A blank base URL on a catalog provider adopts the directory default
	// (dsh: the namespace default), so the UI can create from the directory
	// without re-typing the endpoint.
	if strings.TrimSpace(input.BaseURL) == "" && modelcatalog.HasProvider(strings.TrimSpace(input.Key)) {
		if defaultURL, ok := modelcatalog.ProviderDefaultBaseURL(strings.TrimSpace(input.Key)); ok {
			input.BaseURL = defaultURL
		}
	}
	profile, err := s.Providers.Create(r.Context(), store.CreateProviderInput{
		Key: input.Key, Name: input.Name, ProviderType: input.ProviderType, BaseURL: input.BaseURL,
		APIKey: input.APIKey, Proxy: input.Proxy,
	})
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_provider_profile", err.Error(), false)
		return
	}
	profile.CredentialConfigured = profile.CredentialConfigured || profile.APIKey != ""
	profile.APIKey = ""
	writeData(w, http.StatusCreated, profile)
}

func (s *Server) updateProviderProfile(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name    string `json:"name"`
		BaseURL string `json:"baseUrl"`
		APIKey  string `json:"apiKey"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	profile, err := s.Providers.Update(r.Context(), r.PathValue("providerID"), store.UpdateProviderInput{
		Name: input.Name, BaseURL: input.BaseURL, APIKey: input.APIKey,
	})
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_provider_profile", err.Error(), false)
		return
	}
	profile.CredentialConfigured = profile.CredentialConfigured || profile.APIKey != ""
	profile.APIKey = ""
	writeData(w, http.StatusOK, profile)
}

func (s *Server) deleteProviderProfile(w http.ResponseWriter, r *http.Request) {
	if err := s.Providers.Delete(r.Context(), r.PathValue("providerID")); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_provider_profile", err.Error(), false)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteModelProfile(w http.ResponseWriter, r *http.Request) {
	if err := s.Models.Delete(r.Context(), r.PathValue("modelID")); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_model_profile", err.Error(), false)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updateModelProfile(w http.ResponseWriter, r *http.Request) {
	var input struct {
		DisplayName              *string                  `json:"displayName"`
		ContextWindow            *int                     `json:"contextWindow"`
		MaxTokens                *int                     `json:"maxOutputTokens"`
		SupportsVision           *bool                    `json:"supportsVision"`
		SupportsToolUse          *bool                    `json:"supportsToolUse"`
		SupportsThinking         *bool                    `json:"supportsThinking"`
		ThinkingDialect          *domain.ThinkingDialect  `json:"thinkingDialect"`
		SupportedThinkingEfforts *[]domain.ThinkingEffort `json:"supportedThinkingEfforts"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	profile, err := s.Models.Update(r.Context(), r.PathValue("modelID"), store.UpdateModelInput{
		DisplayName: input.DisplayName, ContextWindow: input.ContextWindow, MaxTokens: input.MaxTokens,
		SupportsVision: input.SupportsVision, SupportsToolUse: input.SupportsToolUse,
		SupportsThinking: input.SupportsThinking, ThinkingDialect: input.ThinkingDialect,
		SupportedThinkingEfforts: input.SupportedThinkingEfforts,
	})
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_model_profile", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, profile)
}

func (s *Server) listModelProfiles(w http.ResponseWriter, r *http.Request) {
	profiles, err := s.Models.List(r.Context())
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	writeData(w, http.StatusOK, profiles)
}

func (s *Server) createModelProfile(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ProviderID                    string                  `json:"providerId"`
		ModelName                     string                  `json:"modelName"`
		DisplayName                   string                  `json:"displayName"`
		ContextWindow                 int                     `json:"contextWindow"`
		MaxOutputTokens               int                     `json:"maxOutputTokens"`
		InputCostUSDMicrosPerMillion  int64                   `json:"inputCostUsdMicrosPerMillion"`
		OutputCostUSDMicrosPerMillion int64                   `json:"outputCostUsdMicrosPerMillion"`
		SupportsVision                bool                    `json:"supportsVision"`
		SupportsToolUse               bool                    `json:"supportsToolUse"`
		SupportsThinking              bool                    `json:"supportsThinking"`
		ThinkingDialect               domain.ThinkingDialect  `json:"thinkingDialect"`
		SupportedThinkingEfforts      []domain.ThinkingEffort `json:"supportedThinkingEfforts"`
		IsDefault                     bool                    `json:"isDefault"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	profile, err := s.Models.Create(r.Context(), store.CreateModelInput{
		ProviderID: input.ProviderID, ModelName: input.ModelName, DisplayName: input.DisplayName,
		ContextWindow: input.ContextWindow, MaxOutputTokens: input.MaxOutputTokens,
		InputCostUSDMicrosPerMillion:  input.InputCostUSDMicrosPerMillion,
		OutputCostUSDMicrosPerMillion: input.OutputCostUSDMicrosPerMillion,
		SupportsVision:                input.SupportsVision, SupportsToolUse: input.SupportsToolUse,
		SupportsThinking: input.SupportsThinking, ThinkingDialect: input.ThinkingDialect,
		SupportedThinkingEfforts: input.SupportedThinkingEfforts, IsDefault: input.IsDefault,
	})
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_model_profile", err.Error(), false)
		return
	}
	writeData(w, http.StatusCreated, profile)
}

func (s *Server) setDefaultModelProfile(w http.ResponseWriter, r *http.Request) {
	if err := s.Models.SetDefault(r.Context(), r.PathValue("modelID")); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_model_profile", err.Error(), false)
		return
	}
	profiles, err := s.Models.List(r.Context())
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	for _, profile := range profiles {
		if profile.ID == r.PathValue("modelID") {
			writeData(w, http.StatusOK, profile)
			return
		}
	}
	writeError(w, r, http.StatusNotFound, "model_profile_not_found", "model profile not found", false)
}

func (s *Server) listPolicyProfiles(w http.ResponseWriter, r *http.Request) {
	kind := domain.PolicyKind(r.URL.Query().Get("kind"))
	profiles, err := s.Policies.List(r.Context(), kind)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	writeData(w, http.StatusOK, profiles)
}

func (s *Server) createPolicyProfile(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name   string            `json:"name"`
		Kind   domain.PolicyKind `json:"kind"`
		Config json.RawMessage   `json:"config"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	profile, err := s.Policies.CreateVersion(r.Context(), store.CreatePolicyInput{
		Name: input.Name, Kind: input.Kind, Config: input.Config})
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_policy_profile", err.Error(), false)
		return
	}
	writeData(w, http.StatusCreated, profile)
}

func (s *Server) setDefaultPolicyProfile(w http.ResponseWriter, r *http.Request) {
	if err := s.Policies.SetDefault(r.Context(), r.PathValue("policyID")); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_policy_profile", err.Error(), false)
		return
	}
	profile, err := s.Policies.FindByID(r.Context(), r.PathValue("policyID"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, "policy_profile_not_found", err.Error(), false)
		return
	}
	writeData(w, http.StatusOK, profile)
}

func (s *Server) deactivatePolicyProfile(w http.ResponseWriter, r *http.Request) {
	if err := s.Policies.Deactivate(r.Context(), r.PathValue("policyID")); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, store.ErrPolicyNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, r, status, "policy_profile_not_found", err.Error(), false)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
