package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type RunKind string

const (
	RunKindAgent             RunKind = "agent"
	RunKindContextCompaction RunKind = "context_compaction"
	RunKindDelegatedAgent    RunKind = "delegated_agent"
)

// RunClass is who a Run is for, and it decides which permits the Run needs.
// The run coordinator owns the permit mechanics; agentflow names the class of
// every child it creates. Both read this one type.
type RunClass string

const (
	// RunClassInteractive is a person's turn, or a Run they asked for.
	RunClassInteractive RunClass = "interactive"
	// RunClassBatch is a Graph task child or a delegated child Run: work the
	// person started but is not waiting on turn by turn.
	RunClassBatch RunClass = "batch"
)

type RunStatus string

const (
	RunQueued                 RunStatus = "queued"
	RunRunning                RunStatus = "running"
	RunWaitingForApproval     RunStatus = "waiting_for_approval"
	RunWaitingDelegationAdmit RunStatus = "waiting_delegation_admission"
	RunWaitingChildren        RunStatus = "waiting_children"
	RunSucceeded              RunStatus = "succeeded"
	RunFailed                 RunStatus = "failed"
	RunCancelled              RunStatus = "cancelled"
	RunInterrupted            RunStatus = "interrupted"
)

func (s RunStatus) Terminal() bool {
	switch s {
	case RunSucceeded, RunFailed, RunCancelled, RunInterrupted:
		return true
	default:
		return false
	}
}

func CanTransitionRun(from, to RunStatus) bool {
	switch from {
	case RunQueued:
		return to == RunRunning || to == RunCancelled || to == RunInterrupted
	case RunRunning:
		return to == RunWaitingForApproval || to == RunWaitingDelegationAdmit ||
			to == RunWaitingChildren || to == RunSucceeded || to == RunFailed ||
			to == RunCancelled || to == RunInterrupted
	case RunWaitingForApproval:
		return to == RunQueued || to == RunCancelled || to == RunInterrupted
	case RunWaitingDelegationAdmit:
		return to == RunQueued || to == RunWaitingChildren || to == RunCancelled || to == RunInterrupted
	case RunWaitingChildren:
		return to == RunQueued || to == RunCancelled || to == RunInterrupted
	default:
		return false
	}
}

// NonTerminalRunStatuses is every status in which a Run may still schedule or
// execute work: it is the one definition of "this Run is live".
//
// It exists because the queries that ask that question each used to spell out
// their own subset, and they disagreed: cancellation looked for three statuses
// while the child-ownership snapshot looked for five, so a Run parked in
// waiting_children survived a cancellation its children did not, resumed when
// they settled, and billed for work the user had already stopped. Being a slice
// also means a new status has to be classified here once instead of in every
// query.
var NonTerminalRunStatuses = []RunStatus{
	RunQueued, RunRunning, RunWaitingForApproval, RunWaitingDelegationAdmit, RunWaitingChildren,
}

// TerminalRunStatuses is the complement: the statuses after which a Run holds no
// work. Terminal() remains the per-value question; this slice exists for the
// queries that need to name the whole set, and a test pins the two views to each
// other so they cannot drift.
var TerminalRunStatuses = []RunStatus{RunSucceeded, RunFailed, RunCancelled, RunInterrupted}

// IsNonTerminalRunStatus reports whether status appears in
// NonTerminalRunStatuses. It is the Go-side counterpart of the SQL list the
// store renders from the same slice.

// IsNonTerminalRunStatus reports whether status appears in
// NonTerminalRunStatuses. It is the Go-side counterpart of the SQL list the
// store renders from the same slice.
func IsNonTerminalRunStatus(status RunStatus) bool {
	for _, candidate := range NonTerminalRunStatuses {
		if candidate == status {
			return true
		}
	}
	return false
}

// RunStatusListSQL renders statuses as a parenthesized SQL literal list, e.g.
// ('queued','running'). Packages that ask a liveness question in SQL render it
// from these slices rather than spelling out their own subset, which is how the
// subsets drifted apart in the first place. Callers pass the status constants and
// nothing else — no value here reaches it from a request — so inlining them into
// the statement cannot inject anything.
func RunStatusListSQL(statuses []RunStatus) string {
	quoted := make([]string, 0, len(statuses))
	for _, status := range statuses {
		quoted = append(quoted, "'"+string(status)+"'")
	}
	return "(" + strings.Join(quoted, ",") + ")"
}

type TurnStatus string

const (
	TurnPending            TurnStatus = "pending"
	TurnRunning            TurnStatus = "running"
	TurnWaitingForApproval TurnStatus = "waiting_for_approval"
	TurnSucceeded          TurnStatus = "succeeded"
	TurnFailed             TurnStatus = "failed"
	TurnCancelled          TurnStatus = "cancelled"
	TurnInterrupted        TurnStatus = "interrupted"
)

type PolicyKind string

const (
	PolicyKindTool       PolicyKind = "tool"
	PolicyKindTurn       PolicyKind = "turn"
	PolicyKindVision     PolicyKind = "vision"
	PolicyKindCompaction PolicyKind = "compaction"
)

type PolicySnapshot struct {
	ID      string          `json:"id"`
	Kind    PolicyKind      `json:"kind"`
	Version int             `json:"version"`
	Config  json.RawMessage `json:"config"`
}

type ModelRuntimeSnapshot struct {
	ProviderProfileID        string           `json:"providerProfileId"`
	ModelProfileID           string           `json:"modelProfileId"`
	APIModel                 string           `json:"apiModel"`
	API                      string           `json:"api,omitempty"`
	BaseURL                  string           `json:"baseUrl"`
	CredentialRef            string           `json:"credentialRef,omitempty"`
	APIKey                   string           `json:"-"`
	Proxy                    string           `json:"proxy,omitempty"`
	ContextTokens            int              `json:"contextTokens"`
	MaxOutputTokens          int              `json:"maxOutputTokens"`
	SupportsVision           bool             `json:"supportsVision"`
	SupportsToolUse          bool             `json:"supportsToolUse"`
	SupportsThinking         bool             `json:"supportsThinking"`
	ThinkingDialect          ThinkingDialect  `json:"thinkingDialect"`
	SupportedThinkingEfforts []ThinkingEffort `json:"supportedThinkingEfforts"`
}

// Protocol returns the frozen wire protocol, defaulting to
// openai-completions for legacy snapshots that predate the API field.
func (m ModelRuntimeSnapshot) Protocol() string {
	if m.API == "" {
		return APIOpenAICompletions
	}
	return m.API
}

type FrozenRoutingConfig struct {
	Candidates     []ModelRuntimeSnapshot `json:"candidates"`
	Threshold      float64                `json:"threshold"`
	Pinned         bool                   `json:"pinned"`
	AllowAutoRoute bool                   `json:"allowAutoRoute"`
}

type FrozenHeroExecution struct {
	ObjectID          string         `json:"objectId"`
	VersionID         string         `json:"versionId"`
	Version           int            `json:"version"`
	Handle            string         `json:"handle"`
	DisplayName       string         `json:"displayName"`
	ConfigDigest      string         `json:"configDigest"`
	Authority         HeroAuthority  `json:"authority"`
	PermissionCeiling PermissionMode `json:"permissionCeiling"`
	AllowedTools      []string       `json:"allowedTools"`
	Skills            HeroSkills     `json:"skills"`
	// FrozenSkills pins the Hero's preload Skills by content digest at config
	// freeze time. It is a separate field so old run snapshots (which only have
	// Skills) stay readable and unpinned; an empty ref digest also stays
	// unpinned for compatibility.
	FrozenSkills   FrozenSkillRefs `json:"frozenSkills,omitempty"`
	OutputContract string          `json:"outputContract"`
	// ReportContract is the frozen enforceable report shape (nil for every Hero
	// written before the field existed). It rides the snapshot so a Run records
	// what its child was actually required to produce.
	ReportContract *HeroReportContract `json:"reportContract,omitempty"`
}

type EffectiveRunConfig struct {
	ProviderProfileID string                     `json:"providerProfileId"`
	ModelProfileID    string                     `json:"modelProfileId"`
	APIModel          string                     `json:"apiModel"`
	ContextTokens     int                        `json:"contextTokens"`
	MaxOutputTokens   int                        `json:"maxOutputTokens"`
	MaxIterations     int                        `json:"maxIterations"`
	ThinkingEffort    ThinkingEffort             `json:"thinkingEffort"`
	ToolExecution     ToolExecutionConfig        `json:"toolExecution"`
	InitialRuntime    ModelRuntimeSnapshot       `json:"initialRuntime"`
	Routing           FrozenRoutingConfig        `json:"routing"`
	ToolPolicy        PolicySnapshot             `json:"toolPolicy"`
	TurnPolicy        PolicySnapshot             `json:"turnPolicy"`
	VisionPolicy      PolicySnapshot             `json:"visionPolicy"`
	CompactionPolicy  PolicySnapshot             `json:"compactionPolicy"`
	CompactionRuntime ModelRuntimeSnapshot       `json:"compactionRuntime"`
	HookConfig        EffectiveHookConfig        `json:"hookConfig"`
	ToolPolicyHooks   []ProjectToolPolicyHook    `json:"toolPolicyHooks,omitempty"`
	WorkspaceSecurity *WorkspaceSecuritySnapshot `json:"workspaceSecurity,omitempty"`
	Hero              *FrozenHeroExecution       `json:"hero,omitempty"`
	// SelectedSkills are the global Skills the user attached to this turn. The
	// Hero's preload bindings live in Hero.FrozenSkills; this list is disjoint
	// from them by construction, so the prompt order needs no precedence rule.
	SelectedSkills FrozenSkillRefs `json:"selectedSkills,omitempty"`
	// Delegation is the frozen root budget policy snapshot for a top-level Host
	// Run. Children inherit the root policy fact but cannot replace it.
	Delegation *DelegationPolicySnapshot `json:"delegation,omitempty"`
}

// DelegationPolicySnapshot is the frozen ceiling applied to every delegation
// reservation of one top-level Host Run. It is resolved from the Session's
// delegation policy profile once, when the Run's effective config freezes.
type DelegationPolicySnapshot struct {
	ID                    string            `json:"id"`
	Version               int               `json:"version"`
	MaxConcurrentChildren int               `json:"maxConcurrentChildren"`
	Budget                BudgetCeilingJSON `json:"budget"`
	Digest                string            `json:"digest"`
}

type WorkspaceSecuritySnapshot struct {
	WorkspaceID   string    `json:"workspaceId"`
	CanonicalRoot string    `json:"canonicalRoot"`
	Trusted       bool      `json:"trusted"`
	TrustedAt     time.Time `json:"trustedAt"`
}

// EffectiveHookConfig is the frozen hooks configuration for a single run.
// It captures the resolved hook set, workspace trust snapshot, and any
// additional context injected by the RunStart hook.
type EffectiveHookConfig struct {
	ResolvedHookSet json.RawMessage `json:"resolvedHookSet"`
	HookSetDigest   string          `json:"hookSetDigest"`
	WorkspaceID     string          `json:"workspaceId"`
	WorkspaceRoot   string          `json:"workspaceRoot"`
	TrustedAt       time.Time       `json:"trustedAt"`
	RunStartContext string          `json:"runStartContext,omitempty"`
}

// RunTelemetryPayload is the structured run summary emitted as the durable
// run_telemetry event immediately before any terminal run event, so SSE
// consumers always receive it before the stream closes.
type RunTelemetryPayload struct {
	Iterations            int                   `json:"iterations"`
	ModelCalls            int                   `json:"modelCalls"`
	InputTokens           int                   `json:"inputTokens"`
	OutputTokens          int                   `json:"outputTokens"`
	CachedTokens          int                   `json:"cachedTokens"`
	MaxContextUtilization float64               `json:"maxContextUtilization"`
	ToolTimings           map[string]ToolTiming `json:"toolTimings"`
	DurationMS            int64                 `json:"durationMs"`
	Partial               bool                  `json:"partial,omitempty"`
}

// ToolTiming aggregates per-tool execution statistics for telemetry.
type ToolTiming struct {
	Count      int   `json:"count"`
	ErrorCount int   `json:"errorCount"`
	TotalMS    int64 `json:"totalMs"`
}

// HookOutcome records the result of a decision-style hook execution.
type HookOutcome struct {
	HookID            string
	Blocked           bool
	Reason            string
	AdditionalContext string
}

// IsEmpty reports whether the hook config has no configured hooks.
func (c EffectiveHookConfig) IsEmpty() bool {
	return len(c.ResolvedHookSet) == 0 || string(c.ResolvedHookSet) == "null" || string(c.ResolvedHookSet) == "{}"
}

type RunOutput struct {
	Messages  []ChatMessage
	Suspended bool
	// Adding RunOutput
	Waiting bool
	// Terminal carries the child's submit_result contract. Only set for
	// delegated_agent Runs; the child finalizer stores it instead of publishing.
	Terminal *SubmitResult
}

type ErrorCode string

const (
	ErrorProviderUnavailable            ErrorCode = "provider_unavailable"
	ErrorProviderConfigurationInvalid   ErrorCode = "provider_configuration_invalid"
	ErrorProviderCredentialUnavailable  ErrorCode = "provider_credential_unavailable"
	ErrorProviderAuthentication         ErrorCode = "provider_authentication_failed"
	ErrorProviderModelNotFound          ErrorCode = "provider_model_not_found"
	ErrorProviderRateLimited            ErrorCode = "provider_rate_limited"
	ErrorProviderTimeout                ErrorCode = "provider_request_timeout"
	ErrorProviderRequestRejected        ErrorCode = "provider_request_rejected"
	ErrorModelStreamInterrupted         ErrorCode = "model_stream_interrupted"
	ErrorModelOutputTruncated           ErrorCode = "model_output_truncated"
	ErrorModelProtocol                  ErrorCode = "model_protocol_error"
	ErrorEventPersistence               ErrorCode = "event_persistence_failed"
	ErrorToolBatchFailed                ErrorCode = "tool_batch_failed"
	ErrorStuckToolLoop                  ErrorCode = "stuck_tool_loop"
	ErrorMaxIterations                  ErrorCode = "max_iterations_exceeded"
	ErrorRunCancelled                   ErrorCode = "run_cancelled"
	ErrorToolPolicyFailed               ErrorCode = "tool_policy_failed"
	ErrorToolPolicyTerminated           ErrorCode = "tool_policy_terminated"
	ErrorWorkspaceConfigChanged         ErrorCode = "workspace_config_changed"
	ErrorTurnPolicyFailed               ErrorCode = "turn_policy_failed"
	ErrorModelRouteFailed               ErrorCode = "model_route_failed"
	ErrorVisionUnsupported              ErrorCode = "vision_unsupported"
	ErrorVisionFallbackFailed           ErrorCode = "vision_fallback_failed"
	ErrorImageInvalid                   ErrorCode = "image_invalid"
	ErrorSessionBusy                    ErrorCode = "session_busy"
	ErrorSessionCompacting              ErrorCode = "session_compacting"
	ErrorCompactionNotAllowed           ErrorCode = "compaction_not_allowed"
	ErrorCompactionNothingToCompact     ErrorCode = "compaction_nothing_to_compact"
	ErrorCompactionModelUnavailable     ErrorCode = "compaction_model_unavailable"
	ErrorCompactionConfigInvalid        ErrorCode = "compaction_config_invalid"
	ErrorCompactionInputTooLarge        ErrorCode = "compaction_input_too_large"
	ErrorContextTurnTooLarge            ErrorCode = "context_turn_too_large"
	ErrorCompactionProviderFailed       ErrorCode = "compaction_provider_failed"
	ErrorCompactionOutputInvalid        ErrorCode = "compaction_output_invalid"
	ErrorCompactionCheckpointInvalid    ErrorCode = "compaction_checkpoint_invalid"
	ErrorCompactionCancelled            ErrorCode = "compaction_cancelled"
	ErrorContextCompactionRequired      ErrorCode = "context_compaction_required"
	ErrorContextOverflow                ErrorCode = "context_overflow"
	ErrorContextOverflowAfterCompaction ErrorCode = "context_overflow_after_compaction"
	ErrorContextOverflowInRun           ErrorCode = "context_overflow_in_run"
	ErrorHistoryLookupForbidden         ErrorCode = "history_lookup_forbidden"
	ErrorHistoryLookupOutOfRange        ErrorCode = "history_lookup_out_of_range"
	ErrorApprovalCheckpointInvalid      ErrorCode = "approval_checkpoint_invalid"
	ErrorCommitFormatNotEnabled         ErrorCode = "commit_format_not_enabled"
	ErrorContextProjectionNotEnabled    ErrorCode = "context_projection_not_enabled"
	ErrorInvocationTargetInvalid        ErrorCode = "invocation_target_invalid"
	// ErrorSkillNotFound refuses a turn that names a Skill the catalog cannot
	// resolve: the frozen prompt must never claim provenance it cannot prove.
	ErrorSkillNotFound ErrorCode = "skill_not_found"
	// ErrorTooManySkills refuses a selection larger than one prompt should carry.
	ErrorTooManySkills              ErrorCode = "too_many_skills"
	ErrorIncompleteTerminalContract ErrorCode = "incomplete_terminal_contract"
	// ErrorReportContractViolation is a delegated child that ended completed but
	// whose submit_result does not keep the shape its Hero's report contract
	// promised. It is a distinct code because a well-formed report that breaks
	// its promise is not a missing one.
	ErrorReportContractViolation         ErrorCode = "report_contract_violation"
	ErrorDelegationBudgetExceeded        ErrorCode = "delegation_budget_exceeded"
	ErrorDelegationNotAuthorized         ErrorCode = "delegation_not_authorized"
	ErrorHeroDelegationRevoked           ErrorCode = "hero_delegation_revoked"
	ErrorDelegationGenerationConflict    ErrorCode = "delegation_generation_conflict"
	ErrorDelegationDagInvalid            ErrorCode = "delegation_dag_invalid"
	ErrorDelegationRetryIneligible       ErrorCode = "delegation_retry_ineligible"
	ErrorDelegationRetryApprovalRequired ErrorCode = "delegation_retry_budget_approval_required"
	ErrorDelegationRetrySnapshotMismatch ErrorCode = "delegation_retry_snapshot_mismatch"
	ErrorDelegationCompletionConflict    ErrorCode = "delegation_completion_conflict"
	ErrorDelegationInputStale            ErrorCode = "delegation_input_stale"
	ErrorDelegationFollowUpForbidden     ErrorCode = "delegation_follow_up_forbidden"
	ErrorTranscriptShadowMissing         ErrorCode = "transcript_shadow_missing"
	ErrorTranscriptShadowMismatch        ErrorCode = "transcript_shadow_mismatch"
	ErrorTranscriptCorrupt               ErrorCode = "transcript_corrupt"
	ErrorGraphBindingRequired            ErrorCode = "graph_binding_required"
	ErrorGraphBindingDisabled            ErrorCode = "graph_binding_disabled"
	ErrorGraphBindingRevisionMissing     ErrorCode = "graph_binding_revision_missing"
	ErrorGraphBindingRevisionMismatch    ErrorCode = "graph_binding_revision_mismatch"
	ErrorFanOutCountOutOfRange           ErrorCode = "fan_out_count_out_of_range"
	ErrorFanOutOverValueNotList          ErrorCode = "fan_out_over_value_not_list"
	ErrorFanOutItemNotScalar             ErrorCode = "fan_out_item_not_scalar"
	ErrorInputTypeMismatch               ErrorCode = "input_type_mismatch"
	// ErrorInfraHoldExhausted is a task that kept hitting an infrastructure
	// failure (provider rate-limit / credential) past its bounded hold budget.
	// It is a named terminal code, not an endless running node: the delay is
	// bounded by hold_count and a wall-clock cap, and exceeding either fails the
	// task with this code instead of holding forever.
	ErrorInfraHoldExhausted ErrorCode = "infra_hold_exhausted"
	// ErrorForkRunNotTerminal is a fork requested from a run that has not reached
	// a terminal verdict: only a completed or failed run has a stable checkpoint
	// to fork from.
	ErrorForkRunNotTerminal ErrorCode = "fork_run_not_terminal"
	// ErrorForkTaskUnknown is a fork whose fromTask is not a task of the source
	// run's frozen revision.
	ErrorForkTaskUnknown ErrorCode = "fork_task_unknown"
	// ErrorForkRevisionUnreadable is a fork whose source run has no readable
	// frozen definition/revision (legacy or corrupt): the fork never seeds from
	// an empty plan.
	ErrorForkRevisionUnreadable ErrorCode = "fork_revision_unreadable"
	// ErrorForkIdempotencyConflict is a fork whose Idempotency-Key was already
	// used on the same source run with a different fromTask: the key belongs to
	// the original request, so a changed fork point is a new request, not a retry.
	ErrorForkIdempotencyConflict ErrorCode = "fork_idempotency_conflict"
)

type CodedError struct {
	Code  ErrorCode
	Cause error
}

func (e *CodedError) Error() string {
	if e.Cause == nil {
		return string(e.Code)
	}
	return fmt.Sprintf("%s: %v", e.Code, e.Cause)
}

func (e *CodedError) Unwrap() error { return e.Cause }

func NewCodedError(code ErrorCode, cause error) error {
	var existing *CodedError
	if errors.As(cause, &existing) && existing.Code == code {
		return cause
	}
	return &CodedError{Code: code, Cause: cause}
}

func ErrorCodeOf(err error) ErrorCode {
	if errors.Is(err, context.Canceled) {
		return ErrorRunCancelled
	}
	var coded *CodedError
	if errors.As(err, &coded) {
		return coded.Code
	}
	return ErrorToolBatchFailed
}

type CommitFormatVersion int

const (
	CommitFormatLegacyV1  CommitFormatVersion = 1
	CommitFormatSpeakerV2 CommitFormatVersion = 2
)

type PublishMode string

const (
	PublishPublicFinal     PublishMode = "public_final"
	PublishPrivateToParent PublishMode = "private_to_parent"
)

// PromptSectionKind classifies one contributing layer of a composed system
// prompt. It is provenance metadata for readers, never a precedence rule:
// precedence is the segment order frozen into the Run.
//
// The vocabulary follows the platform/authoring split of
// docs/design-philosophy.md: a section the platform owns (base, hero envelope)
// is closed, while a section that renders an authoring object (Hero definition,
// Skill body, project instruction file) is open but frozen at Run start.
type PromptSectionKind string

const (
	PromptSectionBase          PromptSectionKind = "base"
	PromptSectionHero          PromptSectionKind = "hero"
	PromptSectionContext       PromptSectionKind = "context"
	PromptSectionSkillsCatalog PromptSectionKind = "skills_catalog"
	PromptSectionHeroCatalog   PromptSectionKind = "hero_catalog"
	PromptSectionSkillPreload  PromptSectionKind = "skill_preload"
)

// PromptSection identifies one frozen contribution to a Run's system prompt:
// what produced it, how many bytes it contributed, and the digest of exactly
// those bytes. The text itself is deliberately absent: it is stored once per
// distinct composition, keyed by SystemPromptSnapshot.ComposedDigest, so run
// rows stay small and identical compositions are shared.
type PromptSection struct {
	ID      string            `json:"id"`
	Kind    PromptSectionKind `json:"kind"`
	Source  string            `json:"source"`
	Bytes   int               `json:"bytes"`
	Digest  string            `json:"digest"`
	SkillID string            `json:"skillId,omitempty"`
}

type SystemPromptSnapshot struct {
	Version         int    `json:"version"`
	AgentProfileID  string `json:"agentProfileId,omitempty"`
	AgentPrompt     string `json:"agentPrompt"`
	PlatformVersion string `json:"platformVersion"`
	Digest          string `json:"digest"`
	// Sections, SectionsDigest and ComposedDigest are the additive composition
	// provenance recorded once, after the prompt is composed. They are all empty
	// on a Run frozen before composition freezing existed, and such a snapshot
	// still decodes. Sections without SectionsDigest is never valid: an
	// unverifiable record is worse than no record.
	Sections       []PromptSection `json:"sections,omitempty"`
	SectionsDigest string          `json:"sectionsDigest,omitempty"`
	// ComposedDigest addresses the full composed prompt text in prompt_blobs.
	ComposedDigest string `json:"composedDigest,omitempty"`
	// SkillCatalogState and SkillCatalogDigest say why a Skill catalog section
	// is present or absent: the catalog can be materialized, or deliberately
	// skipped because the frozen tool policy denies read. Without them an empty
	// catalog and a disabled one are indistinguishable to a reader.
	SkillCatalogState  SkillCatalogState `json:"skillCatalogState,omitempty"`
	SkillCatalogDigest string            `json:"skillCatalogDigest,omitempty"`
}

// SkillCatalogState records why a Run's Skill catalog section is present or
// absent. It is part of the frozen composition record: the catalog can be
// materialized, or deliberately skipped because the frozen tool policy denies
// read, and without the state an empty catalog and a disabled one look the same
// to a reader.
type SkillCatalogState string

const (
	// SkillCatalogUnrecorded is the zero value: the Run predates composition
	// freezing, so no catalog decision was recorded.
	SkillCatalogUnrecorded   SkillCatalogState = ""
	SkillCatalogMaterialized SkillCatalogState = "materialized"
	SkillCatalogDisabled     SkillCatalogState = "disabled"
)

type SystemPromptMetadata struct {
	Version         int    `json:"version"`
	AgentProfileID  string `json:"agentProfileId,omitempty"`
	PlatformVersion string `json:"platformVersion"`
	Digest          string `json:"digest"`
	// SectionsDigest and ComposedDigest index the frozen prompt composition.
	// They are empty on a Run that recorded none, so a carrier can tell whether
	// the composition detail endpoint has anything to return without calling it.
	// The section list and the prompt text stay on that endpoint: a Run listing
	// must not carry tens of kilobytes per row.
	SectionsDigest string `json:"sectionsDigest,omitempty"`
	ComposedDigest string `json:"composedDigest,omitempty"`
}

type AgentRun struct {
	ID                    string                `json:"id"`
	TurnID                string                `json:"turnId,omitempty"`
	SessionID             string                `json:"sessionId"`
	RunKind               RunKind               `json:"runKind"`
	BaseMessageID         string                `json:"baseMessageId,omitempty"`
	Attempt               int                   `json:"attempt"`
	Status                RunStatus             `json:"status"`
	AssistantMessageID    *string               `json:"assistantMessageId,omitempty"`
	RetryOfRunID          string                `json:"retryOfRunId,omitempty"`
	CommitFormatVersion   CommitFormatVersion   `json:"commitFormatVersion"`
	SystemPrompt          *SystemPromptMetadata `json:"systemPrompt,omitempty"`
	ParentRunID           string                `json:"parentRunId,omitempty"`
	RootRunID             string                `json:"rootRunId,omitempty"`
	ExecutionDepth        int                   `json:"executionDepth"`
	PublishMode           PublishMode           `json:"publishMode"`
	SpeakerSnapshot       json.RawMessage       `json:"speakerSnapshot"`
	ContextSnapshot       json.RawMessage       `json:"contextSnapshot"`
	ContextSnapshotDigest string                `json:"contextSnapshotDigest,omitempty"`
	RequestedConfig       json.RawMessage       `json:"requestedConfig"`
	EffectiveConfig       json.RawMessage       `json:"effectiveConfig"`
	ErrorCode             *string               `json:"errorCode,omitempty"`
	ErrorMessage          *string               `json:"errorMessage,omitempty"`
	StartedAt             *time.Time            `json:"startedAt,omitempty"`
	FinishedAt            *time.Time            `json:"finishedAt,omitempty"`
	CreatedAt             time.Time             `json:"createdAt"`
}

func (r AgentRun) MarshalJSON() ([]byte, error) {
	type plain AgentRun
	encoded, err := json.Marshal(plain(r))
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		return nil, err
	}
	if effective, ok := payload["effectiveConfig"]; ok {
		redactRunConfig(effective)
	}
	return json.Marshal(payload)
}

func redactRunConfig(value any) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			switch key {
			case "credentialRef", "apiKey", "systemPrompt", "agentPrompt":
				delete(typed, key)
			default:
				redactRunConfig(child)
			}
		}
	case []any:
		for _, child := range typed {
			redactRunConfig(child)
		}
	}
}

type RunMessage struct {
	ID         string            `json:"id"`
	RunID      string            `json:"runId"`
	Ordinal    int               `json:"ordinal"`
	Role       Role              `json:"role"`
	Content    []ContentBlock    `json:"content"`
	Visibility MessageVisibility `json:"visibility"`
	CreatedAt  time.Time         `json:"createdAt"`
}

type RunEvent struct {
	EventID   int64
	RunID     string
	Seq       int64
	EventType string
	Payload   json.RawMessage
	CreatedAt time.Time
}

// LiveRunEvent is a transient rendering delta delivered over live channels
// (SSE event: live frame, WS durability: live). It has no EventID, never
// advances the client cursor, and is never stored in the durable event log.
// Lost live events are acceptable — the final durable state (message_committed,
// tool_call_completed) always covers the gap on reconnect.
type LiveRunEvent struct {
	RunID     string          `json:"runId"`
	Type      string          `json:"type"`
	StreamID  string          `json:"streamId"` // tool call id + stream, e.g. "call-1:stdout"
	LiveSeq   int64           `json:"liveSeq"`  // connection-local sequence, not durable
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"createdAt"`
}

// Live event type constants — these are rendering deltas, not state transitions.
const (
	LiveTextDelta              = "text_delta"
	LiveThinkingDelta          = "thinking_delta"
	LiveToolCallDelta          = "tool_call_delta"
	LiveVisionDescriptionDelta = "vision_description_delta"
	LiveToolOutputDelta        = "tool_output_delta"
	// LiveChildProgress is a live-only activity delta for a delegated task
	// child, published on the PARENT run's live channel so the parent surface
	// can render per-task activity without a second subscription. It is never
	// persisted; delegation state transitions remain the durable source.
	LiveChildProgress = "child_progress"
)

type PendingEvent struct {
	EventType string
	Payload   json.RawMessage
}

type InvocationTargetKind string

const (
	InvocationTargetHost InvocationTargetKind = "host"
	InvocationTargetHero InvocationTargetKind = "hero"
)

type InvocationContextMode string

const (
	InvocationContextRoom    InvocationContextMode = "room"
	InvocationContextFresh   InvocationContextMode = "fresh"
	InvocationContextReplyTo InvocationContextMode = "reply_to"
	InvocationContextTask    InvocationContextMode = "task_only"
)

type HeroInvocationTarget struct {
	Kind        InvocationTargetKind  `json:"kind"`
	ObjectID    string                `json:"objectId"`
	VersionID   string                `json:"versionId"`
	ContextMode InvocationContextMode `json:"contextMode"`
	ReplyTo     []string              `json:"replyTo,omitempty"`
}

type SubmitTurnInput struct {
	SessionID       string
	ClientRequestID string
	BaseMessageID   string
	Text            string
	Parts           []ContentBlock
	RequestedConfig json.RawMessage
	// Skills are the global Skills the user attached to this turn, already
	// resolved against the catalog at submit time. Pinning the digest here — not
	// at freeze time — is what makes "the body the user chose" the body the model
	// reads: an edit between submit and execution fails the Run instead of
	// silently replacing the instructions.
	Skills FrozenSkillRefs
}

type SubmitInvocationInput struct {
	SessionID       string
	ClientRequestID string
	BaseMessageID   string
	Text            string
	Parts           []ContentBlock
	Target          HeroInvocationTarget
	RequestedConfig json.RawMessage
	// Skills are the global Skills the user attached to this turn. See
	// SubmitTurnInput.Skills.
	Skills FrozenSkillRefs
}

type TurnSubmission struct {
	TurnID        string   `json:"turnId"`
	UserMessageID string   `json:"userMessageId"`
	Run           AgentRun `json:"run"`
	Existing      bool     `json:"existing"`
	// Skills echoes what the turn carries. A replay of the same idempotency key
	// with a different selection must be visible to the caller rather than
	// silently answered with the first choice.
	Skills []string `json:"skills,omitempty"`
}

type RetryBlockedReason string

const (
	RetryBlockedActiveRun       RetryBlockedReason = "active_run"
	RetryBlockedInactiveTurn    RetryBlockedReason = "inactive_turn"
	RetryBlockedNotLatest       RetryBlockedReason = "not_latest_attempt"
	RetryBlockedProjectedOutput RetryBlockedReason = "projected_output"
	RetryBlockedSideEffect      RetryBlockedReason = "side_effect_boundary"
)

type RunRecovery struct {
	Run           AgentRun           `json:"run"`
	Retryable     bool               `json:"retryable"`
	BlockedReason RetryBlockedReason `json:"blockedReason,omitempty"`
}

type RunRetrySubmission struct {
	SourceRunID string   `json:"sourceRunId"`
	Run         AgentRun `json:"run"`
	Existing    bool     `json:"existing"`
}
