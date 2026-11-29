package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// loadTurnTargetKind reads the invocation target kind of a turn so a format-2
// config freeze can tell a Hero turn (which must resolve a Hero revision) from
// a Host turn (which must not). A missing turn is an invalid invocation target.
func loadTurnTargetKind(ctx context.Context, tx *sql.Tx, turnID string) (string, error) {
	var kind string
	if err := tx.QueryRowContext(ctx, `SELECT target_kind FROM turns WHERE id=?`, turnID).Scan(&kind); err != nil {
		return "", domain.NewCodedError(domain.ErrorInvocationTargetInvalid, fmt.Errorf("load invocation target: %w", err))
	}
	return kind, nil
}

// resolveFrozenHero resolves the Hero a Run executes under, if any. Only a
// format-2 Run can carry one: a delegated child reads the facts frozen on its
// delegation item, a Hero turn resolves the immutable revision, and a Host turn
// keeps the Agent/default base prompt (nil Hero, zero definition, empty prompt).
func (r *RunRepo) resolveFrozenHero(ctx context.Context, tx *sql.Tx, run *domain.AgentRun, requestedConfig requestedRunConfig) (*domain.FrozenHeroExecution, domain.HeroDefinition, string, error) {
	if run.CommitFormatVersion != domain.CommitFormatSpeakerV2 {
		return nil, domain.HeroDefinition{}, "", nil
	}
	if run.RunKind == domain.RunKindDelegatedAgent {
		return r.frozenDelegatedHero(ctx, tx, run)
	}
	targetKind, err := loadTurnTargetKind(ctx, tx, run.TurnID)
	if err != nil {
		return nil, domain.HeroDefinition{}, "", err
	}
	if targetKind != "hero" {
		// A format-2 Host turn (a plain user message on a room lineage already
		// upgraded to the speaker ledger) must keep the Agent/default base
		// prompt instead of failing as if its Hero target were missing.
		return nil, domain.HeroDefinition{}, "", nil
	}
	return r.frozenTurnHero(ctx, tx, run, requestedConfig)
}

// frozenDelegatedHero resolves the exact Hero facts frozen on the delegation
// item at Run start; no global hero SQL is consulted.
func (r *RunRepo) frozenDelegatedHero(ctx context.Context, tx *sql.Tx, run *domain.AgentRun) (*domain.FrozenHeroExecution, domain.HeroDefinition, string, error) {
	var metaJSON string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(di.hero_meta_json, '{}')
		FROM delegation_item_attempts a
		JOIN delegation_items di ON di.id=a.item_id
		WHERE a.child_run_id=?`, run.ID).Scan(&metaJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
				errors.New("child Run has no frozen delegation Hero meta"))
		}
		return nil, domain.HeroDefinition{}, "", err
	}
	if strings.TrimSpace(metaJSON) == "" || strings.TrimSpace(metaJSON) == "{}" {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
			errors.New("file-backed delegated Hero execution requires a frozen Hero meta"))
	}
	var meta DelegationHeroMeta
	if err := json.Unmarshal([]byte(metaJSON), &meta); err != nil {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorProviderConfigurationInvalid,
			fmt.Errorf("decode frozen delegation Hero meta: %w", err))
	}
	if err := validateFrozenDelegationMeta(meta); err != nil {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorProviderConfigurationInvalid, err)
	}
	heroDefinition := meta.Definition
	var frozenSpeaker struct {
		ObjectID     string `json:"objectId"`
		VersionID    string `json:"versionId"`
		Handle       string `json:"handle"`
		DisplayName  string `json:"displayName"`
		ConfigDigest string `json:"configDigest"`
	}
	if err := json.Unmarshal(run.SpeakerSnapshot, &frozenSpeaker); err != nil || frozenSpeaker.ObjectID != meta.ObjectID ||
		frozenSpeaker.VersionID != meta.VersionID || frozenSpeaker.ConfigDigest != meta.ConfigDigest ||
		frozenSpeaker.Handle != meta.Handle || frozenSpeaker.Handle == "" {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorProviderConfigurationInvalid,
			errors.New("child speaker snapshot does not match the frozen Hero meta"))
	}
	allowedContext := false
	for _, allowed := range heroDefinition.ContextPolicy.AllowedModes {
		allowedContext = allowedContext || allowed == domain.HeroContextTask
	}
	if !allowedContext {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
			errors.New("frozen Hero revision does not allow task_only context"))
	}
	if heroDefinition.Authority == domain.HeroAuthorityReadOnly {
		for _, tool := range heroDefinition.AllowedTools {
			if domain.HeroToolRequiresMutation(tool) {
				return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorProviderConfigurationInvalid,
					fmt.Errorf("read-only Hero revision contains mutation tool %s", tool))
			}
		}
	}
	frozenHero := &domain.FrozenHeroExecution{
		ObjectID: meta.ObjectID, VersionID: meta.VersionID, Version: frozenHeroVersion(meta.VersionID),
		Handle: meta.Handle, DisplayName: meta.DisplayName, ConfigDigest: meta.ConfigDigest,
		Authority: heroDefinition.Authority, PermissionCeiling: heroDefinition.PermissionCeiling,
		AllowedTools: append([]string(nil), heroDefinition.AllowedTools...), Skills: heroDefinition.Skills,
		OutputContract: heroDefinition.OutputContract,
		ReportContract: domain.CloneHeroReportContract(heroDefinition.ReportContract),
	}
	return frozenHero, heroDefinition, heroDefinition.HeroPrompt, nil
}

// frozenTurnHero resolves the immutable Hero revision a Hero turn targets and
// verifies the speaker snapshot the Room already committed to.
func (r *RunRepo) frozenTurnHero(ctx context.Context, tx *sql.Tx, run *domain.AgentRun, requestedConfig requestedRunConfig) (*domain.FrozenHeroExecution, domain.HeroDefinition, string, error) {
	var heroID, versionID, contextMode string
	if err := tx.QueryRowContext(ctx, `SELECT target_object_id,target_version_id,context_mode
		FROM turns WHERE id=? AND target_kind='hero'`, run.TurnID).Scan(&heroID, &versionID, &contextMode); err != nil {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorInvocationTargetInvalid, fmt.Errorf("load Hero target: %w", err))
	}
	resolvedHero, err := r.resolveFileHero(ctx, heroID, versionID)
	if err != nil {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorInvocationTargetInvalid, err)
	}
	heroDefinition := resolvedHero.Definition
	allowedContext := false
	for _, allowed := range heroDefinition.ContextPolicy.AllowedModes {
		allowedContext = allowedContext || string(allowed) == contextMode ||
			(allowed == domain.HeroContextReply && contextMode == string(domain.InvocationContextReplyTo))
	}
	if !allowedContext {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
			fmt.Errorf("Hero revision does not allow %s context", contextMode))
	}
	var speaker struct {
		ObjectID, VersionID, Handle, DisplayName, ConfigDigest string
	}
	if err := json.Unmarshal(run.SpeakerSnapshot, &speaker); err != nil || speaker.ObjectID != heroID ||
		speaker.VersionID != versionID || speaker.ConfigDigest != resolvedHero.Revision.Digest || speaker.Handle != resolvedHero.Document.Handle {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorProviderConfigurationInvalid,
			errors.New("Hero speaker snapshot does not match the immutable revision"))
	}
	if requestedConfig.ModelProfileID != "" || len(requestedConfig.CandidateModelProfileIDs) != 0 ||
		requestedConfig.AllowAutoRoute || requestedConfig.ThinkingEffort != "" || requestedConfig.MaxIterations != 0 ||
		requestedConfig.ToolPolicyProfileID != "" {
		return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorProviderConfigurationInvalid,
			errors.New("direct Hero execution does not allow runtime identity, model, loop, or permission overrides"))
	}
	if heroDefinition.Authority == domain.HeroAuthorityReadOnly {
		for _, tool := range heroDefinition.AllowedTools {
			if domain.HeroToolRequiresMutation(tool) {
				return nil, domain.HeroDefinition{}, "", domain.NewCodedError(domain.ErrorProviderConfigurationInvalid,
					fmt.Errorf("read-only Hero revision contains mutation tool %s", tool))
			}
		}
	}
	frozenHero := &domain.FrozenHeroExecution{
		ObjectID: heroID, VersionID: versionID, Version: resolvedHero.Revision.Version,
		Handle: resolvedHero.Document.Handle, DisplayName: resolvedHero.Document.Name,
		ConfigDigest: resolvedHero.Revision.Digest, Authority: heroDefinition.Authority,
		PermissionCeiling: heroDefinition.PermissionCeiling,
		AllowedTools:      append([]string(nil), heroDefinition.AllowedTools...), Skills: heroDefinition.Skills,
		OutputContract: heroDefinition.OutputContract,
		ReportContract: domain.CloneHeroReportContract(heroDefinition.ReportContract),
	}
	return frozenHero, heroDefinition, heroDefinition.HeroPrompt, nil
}
