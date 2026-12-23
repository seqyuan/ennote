package domain

import (
	"encoding/json"
	"strings"
	"time"
)

// DelegationStrategy defines how children are executed.
type DelegationStrategy string

const (
	DelegationStrategySingle   DelegationStrategy = "single"
	DelegationStrategyParallel DelegationStrategy = "parallel"
)

// DelegationExecutionMode changes where the delegation result is delivered.
type DelegationExecutionMode string

const (
	DelegationExecutionBlocking   DelegationExecutionMode = "blocking"
	DelegationExecutionBackground DelegationExecutionMode = "background"
)

// DelegationHandle is the stable delivery identity of one delegation group.
type DelegationHandle struct {
	ID                string                  `json:"id"`
	GroupID           string                  `json:"groupId"`
	SessionID         string                  `json:"sessionId"`
	SourceParentRunID string                  `json:"sourceParentRunId"`
	SourceBranchID    string                  `json:"sourceBranchId"`
	ExecutionMode     DelegationExecutionMode `json:"executionMode"`
	AutoResume        bool                    `json:"autoResume"`
	Status            string                  `json:"status"`
	CreatedAt         time.Time               `json:"createdAt"`
	UpdatedAt         time.Time               `json:"updatedAt"`
}

// DelegationGroupStatus tracks the lifecycle of a delegation group.
type DelegationGroupStatus string

const (
	DelegationGroupPending          DelegationGroupStatus = "pending"
	DelegationGroupWaitingAdmission DelegationGroupStatus = "waiting_admission"
	DelegationGroupWaitingChildren  DelegationGroupStatus = "waiting_children"
	DelegationGroupSettled          DelegationGroupStatus = "settled"
	DelegationGroupCancelled        DelegationGroupStatus = "cancelled"
)

// DelegationItemStatus tracks one child assignment.
type DelegationItemStatus string

const (
	DelegationItemPending   DelegationItemStatus = "pending"
	DelegationItemRunning   DelegationItemStatus = "running"
	DelegationItemBlocked   DelegationItemStatus = "blocked"
	DelegationItemTerminal  DelegationItemStatus = "succeeded"
	DelegationItemFailed    DelegationItemStatus = "failed"
	DelegationItemCancelled DelegationItemStatus = "cancelled"
	DelegationItemNotAuth   DelegationItemStatus = "not_authorized"
)

// DelegationGroup represents one parent tool call's set of children.
type DelegationGroup struct {
	ID               string                `json:"id"`
	ParentRunID      string                `json:"parentRunId"`
	ParentToolCallID string                `json:"parentToolCallId"`
	Strategy         DelegationStrategy    `json:"strategy"`
	Status           DelegationGroupStatus `json:"status"`
	CreatedAt        time.Time             `json:"createdAt"`
}

// DelegationItem is one child assignment within a group.
// DelegationActivityPage is the parent-visible, read-only projection used by
// nested activity UI. It intentionally excludes child prompts and transcripts.
type DelegationActivityPage struct {
	ParentRunID string                    `json:"parentRunId"`
	Groups      []DelegationActivityGroup `json:"groups"`
}

type DelegationActivityGroup struct {
	ID               string                    `json:"id"`
	ParentToolCallID string                    `json:"parentToolCallId"`
	Strategy         DelegationStrategy        `json:"strategy"`
	Status           DelegationGroupStatus     `json:"status"`
	Children         []DelegationChildActivity `json:"children"`
	CreatedAt        time.Time                 `json:"createdAt"`
}

type DelegationChildActivity struct {
	ItemID          string               `json:"itemId"`
	ChildRunID      string               `json:"childRunId,omitempty"`
	Name            string               `json:"name"`
	HeroHandle      string               `json:"heroHandle"`
	HeroDisplayName string               `json:"heroDisplayName"`
	ItemStatus      DelegationItemStatus `json:"itemStatus"`
	RunStatus       RunStatus            `json:"runStatus,omitempty"`
	Result          *SubmitResult        `json:"result,omitempty"`
	ErrorCode       string               `json:"errorCode,omitempty"`
	ErrorMessage    string               `json:"errorMessage,omitempty"`
	CreatedAt       time.Time            `json:"createdAt"`
}

type DelegationItem struct {
	ID             string               `json:"id"`
	GroupID        string               `json:"groupId"`
	ChildRunID     *string              `json:"childRunId,omitempty"`
	Name           string               `json:"name"`
	Skills         []string             `json:"skills,omitempty"`
	Depends        []string             `json:"depends,omitempty"`
	HeroVersionID  string               `json:"heroVersionId"`
	AssignmentJSON json.RawMessage      `json:"assignment"`
	OutputContract string               `json:"outputContract"`
	BudgetJSON     json.RawMessage      `json:"budget"`
	ResultJSON     json.RawMessage      `json:"result,omitempty"`
	Status         DelegationItemStatus `json:"status"`
	Ordinal        int                  `json:"ordinal"`
	CreatedAt      time.Time            `json:"createdAt"`
}

// TaskSpec is the unified task execution unit shared by the runtime task
// graph (delegate_tasks tool, model-authored) and Agent Flow task nodes
// (compile-time task graph, versioned). A task answers who (hero), what
// (goal), with what skills (optional), after which tasks (depends, optional),
// within which budget, and with which output contract.
// InlineHeroSpec is a Host-authored temporary Hero for one task: a prompt plus
// optional model/tool overrides and an explicit write request. The Worker
// synthesizes the frozen HeroDefinition from it, deriving every permission fact
// from the parent Run; the inline Hero is never published, never addressable by
// @, and never reusable across Runs.
type InlineHeroSpec struct {
	Prompt       string   `json:"prompt"`
	Model        string   `json:"model,omitempty"`
	AllowedTools []string `json:"allowedTools,omitempty"`
	Write        bool     `json:"write,omitempty"`
}

// InlineDefaultTools is the read-only tool set an inline Hero gets when it
// does not name tools; the Worker still intersects it with the parent's set.
var InlineDefaultTools = []string{"read", "ls", "grep", "find"}

// Preview is the approval-time view of a temporary Hero: the prompt the Host
// wrote (first lines, bounded), its model and tools, and its write request.
func (s *InlineHeroSpec) Preview() *DelegationInlinePreview {
	if s == nil {
		return nil
	}
	summary := s.Prompt
	if lines := strings.SplitN(summary, "\n", 4); len(lines) > 3 {
		summary = strings.Join(lines[:3], "\n") + "…"
	}
	runes := []rune(summary)
	if len(runes) > 240 {
		summary = string(runes[:240]) + "…"
	}
	tools := s.AllowedTools
	if len(tools) == 0 {
		tools = InlineDefaultTools
	}
	return &DelegationInlinePreview{
		PromptSummary: summary, Model: s.Model,
		AllowedTools: tools, Write: s.Write,
	}
}

type TaskSpec struct {
	Name           string            `json:"name"`
	Hero           string            `json:"hero,omitempty"`
	Inline         *InlineHeroSpec   `json:"inline,omitempty"`
	HeroVersionID  string            `json:"heroVersionId,omitempty"`
	Goal           string            `json:"goal"`
	Skills         []string          `json:"skills,omitempty"`
	Depends        []string          `json:"depends,omitempty"`
	OutputContract string            `json:"outputContract,omitempty"`
	Budget         BudgetCeilingJSON `json:"budget"`
}

// IsDelegationToolName reports whether name is the delegate_tasks tool.
func IsDelegationToolName(name string) bool {
	return name == "delegate_tasks"
}

// BudgetCeilingJSON is the wire representation of a child budget ceiling.
type BudgetCeilingJSON struct {
	MaxModelCalls   int   `json:"maxModelCalls"`
	MaxToolCalls    int   `json:"maxToolCalls"`
	MaxTotalTokens  int64 `json:"maxTotalTokens"`
	MaxOutputTokens int64 `json:"maxOutputTokens"`
	MaxCostMicros   int64 `json:"maxCostUsdMicros"`
	MaxWallTimeMS   int64 `json:"maxWallTimeMs"`
}

// RunBudget is the per-Run budget ledger.
type RunBudget struct {
	RunID                 string     `json:"runId"`
	MaxModelCalls         int        `json:"maxModelCalls"`
	MaxToolCalls          int        `json:"maxToolCalls"`
	MaxTotalTokens        int64      `json:"maxTotalTokens"`
	MaxOutputTokens       int64      `json:"maxOutputTokens"`
	MaxCostUSDMicros      int64      `json:"maxCostUsdMicros"`
	MaxWallTimeMS         int64      `json:"maxWallTimeMs"`
	ConsumedModelCalls    int        `json:"consumedModelCalls"`
	ConsumedToolCalls     int        `json:"consumedToolCalls"`
	ConsumedTokens        int64      `json:"consumedTokens"`
	ConsumedOutputTokens  int64      `json:"consumedOutputTokens"`
	ConsumedCostUSDMicros int64      `json:"consumedCostUsdMicros"`
	StartedAt             *time.Time `json:"startedAt,omitempty"`
	ReservedAt            time.Time  `json:"reservedAt"`
}

// SubmitStatus is the terminal contract status returned by submit_result.
type SubmitStatus string

const (
	SubmitCompleted  SubmitStatus = "completed"
	SubmitBlocked    SubmitStatus = "blocked"
	SubmitNeedsInput SubmitStatus = "needs_input"
)

// SubmitBlocker is why a child stopped short of finishing: the typed half of
// `blocked` / `needs_input`. It exists so a reader does not have to parse the
// summary prose to tell "the evidence is not there" from "a service is down"
// from "a human has to decide". These three strings are the only accepted
// values; they are named once here and referenced by the validator, the
// Attention projection and the Graph fold.
type SubmitBlocker string

const (
	// BlockerMissingEvidence means the child could not obtain the evidence the
	// task needed (a file, an artifact, a source, a reading).
	BlockerMissingEvidence SubmitBlocker = "missing_evidence"
	// BlockerNeedsUserInput means the child needs a human decision or missing
	// facts only the user has.
	BlockerNeedsUserInput SubmitBlocker = "needs_user_input"
	// BlockerExternalWait means something outside this Run has to happen first
	// (a service that is down, a queue that has not drained).
	BlockerExternalWait SubmitBlocker = "external_wait"
)

// SubmitBlockers is the accepted blocker vocabulary, in the order the error
// messages list it.
var SubmitBlockers = []SubmitBlocker{BlockerMissingEvidence, BlockerNeedsUserInput, BlockerExternalWait}

// Valid reports whether b is one of the three accepted blockers. The empty
// value is NOT valid as a blocker: "no blocker" is expressed by omitting the
// field, never by sending an empty string.
func (b SubmitBlocker) Valid() bool {
	for _, accepted := range SubmitBlockers {
		if b == accepted {
			return true
		}
	}
	return false
}

// ExitCodeUnrecorded is the ExitCode of a ToolExecution whose exit status was
// never written down. tool_calls.exit_code is nullable, so a legacy row, a tool
// that ran no process, and a result whose caller supplied no status all read back
// as this sentinel instead of a fabricated 0. A reader must treat it as
// "unknown", never as success and never as failure: IsError is the recorded
// failure fact.
const ExitCodeUnrecorded = -1

// ToolExecution is one shell execution a child Run recorded: the command it ran
// and the output the Worker projected for it. It is the acceptance evidence of
// the tests-passed leaf, which is why it carries no raw (unredacted) content:
// only what a client was already allowed to read.
type ToolExecution struct {
	// Seq is the run-local position of the call; the highest matching Seq is the
	// execution a verdict is decided on.
	Seq        int64
	ToolCallID string
	Tool       string // "bash" | "exec"
	// Command is the raw recorded command of a bash call, else empty.
	Command string
	// Argv is the recorded argument vector of an exec call, else empty.
	Argv []string
	// ExitCode is the recorded exit status, or ExitCodeUnrecorded.
	ExitCode int
	// IsError is the recorded tool-level failure fact (non-zero exit, timeout,
	// kill, artifact error). It is authoritative: ExitCode may be unrecorded.
	IsError bool
	// Output is the projected output, possibly truncated. It never contains the
	// pre-redaction text.
	Output string
	// Truncated reports that Output is not the whole projected output, so an
	// absent summary in it is not evidence of an absent summary.
	Truncated bool
}

// SubmitResult is the structured terminal output of a child Run.
//
// Blocker is the typed reason of a `blocked` or `needs_input` result and is
// refused on `completed`: a finished task has nothing blocking it, and a
// blocked one must say why in a value a machine can read. It is persisted with
// the rest of the result because the whole struct is what delegation_items.result_json
// stores, and it is what the Attention projection and the Graph fold read.
type SubmitResult struct {
	Status       SubmitStatus        `json:"status"`
	Blocker      SubmitBlocker       `json:"blocker,omitempty"`
	Summary      string              `json:"summary"`
	ArtifactRefs []ArtifactReference `json:"artifactRefs,omitempty"`
	Payload      json.RawMessage     `json:"payload,omitempty"`
}

// DelegationGenerationKind is why a generation exists.
type DelegationGenerationKind string

const (
	DelegationGenerationInitial  DelegationGenerationKind = "initial"
	DelegationGenerationRetry    DelegationGenerationKind = "retry"
	DelegationGenerationInput    DelegationGenerationKind = "input"
	DelegationGenerationFollowUp DelegationGenerationKind = "follow_up"
)

// DelegationGenerationStatus tracks one generation lifecycle.
type DelegationGenerationStatus string

const (
	DelegationGenerationAwaitingAuthorization DelegationGenerationStatus = "awaiting_authorization"
	DelegationGenerationQueued                DelegationGenerationStatus = "queued"
	DelegationGenerationRunning               DelegationGenerationStatus = "running"
	DelegationGenerationSettled               DelegationGenerationStatus = "settled"
	DelegationGenerationFailed                DelegationGenerationStatus = "failed"
	DelegationGenerationCancelled             DelegationGenerationStatus = "cancelled"
)

func (s DelegationGenerationStatus) Terminal() bool {
	switch s {
	case DelegationGenerationSettled, DelegationGenerationFailed, DelegationGenerationCancelled:
		return true
	default:
		return false
	}
}

// CanTransitionGeneration reports legal generation transitions. Settled is
// terminal; failed/cancelled are terminal for later generations, but a
// generation-0 initial failure may be superseded by an explicit retry.
func CanTransitionGeneration(from, to DelegationGenerationStatus) bool {
	if from == to {
		return true
	}
	if from.Terminal() {
		return false
	}
	switch from {
	case DelegationGenerationAwaitingAuthorization:
		return to == DelegationGenerationQueued || to == DelegationGenerationCancelled || to == DelegationGenerationFailed
	case DelegationGenerationQueued:
		return to == DelegationGenerationRunning || to == DelegationGenerationCancelled || to == DelegationGenerationFailed
	case DelegationGenerationRunning:
		return to == DelegationGenerationSettled || to == DelegationGenerationFailed || to == DelegationGenerationCancelled
	default:
		return false
	}
}

// DelegationAttemptStatus tracks one child Run execution.
type DelegationAttemptStatus string

const (
	DelegationAttemptQueued        DelegationAttemptStatus = "queued"
	DelegationAttemptRunning       DelegationAttemptStatus = "running"
	DelegationAttemptSucceeded     DelegationAttemptStatus = "succeeded"
	DelegationAttemptBlocked       DelegationAttemptStatus = "blocked"
	DelegationAttemptNeedsInput    DelegationAttemptStatus = "needs_input"
	DelegationAttemptNotAuthorized DelegationAttemptStatus = "not_authorized"
	DelegationAttemptFailed        DelegationAttemptStatus = "failed"
	DelegationAttemptCancelled     DelegationAttemptStatus = "cancelled"
	DelegationAttemptInterrupted   DelegationAttemptStatus = "interrupted"
)

func (s DelegationAttemptStatus) Terminal() bool {
	switch s {
	case DelegationAttemptSucceeded, DelegationAttemptBlocked, DelegationAttemptNeedsInput,
		DelegationAttemptNotAuthorized, DelegationAttemptFailed, DelegationAttemptCancelled,
		DelegationAttemptInterrupted:
		return true
	default:
		return false
	}
}

// CanTransitionAttempt reports legal attempt transitions. Terminal attempts
// are immutable.
func CanTransitionAttempt(from, to DelegationAttemptStatus) bool {
	if from == to {
		return true
	}
	if from.Terminal() {
		return false
	}
	switch from {
	case DelegationAttemptQueued:
		return to == DelegationAttemptRunning || to == DelegationAttemptCancelled || to == DelegationAttemptInterrupted
	case DelegationAttemptRunning:
		return to == DelegationAttemptSucceeded || to == DelegationAttemptBlocked ||
			to == DelegationAttemptNeedsInput || to == DelegationAttemptNotAuthorized ||
			to == DelegationAttemptFailed || to == DelegationAttemptCancelled || to == DelegationAttemptInterrupted
	default:
		return false
	}
}

// AttemptRetryEligible reports whether a terminal attempt may be selected by a
// retry generation. Succeeded/blocked/needs_input use the continuation
// commands instead; not_authorized is an admission outcome, not a retry target.
func AttemptRetryEligible(status DelegationAttemptStatus) bool {
	switch status {
	case DelegationAttemptFailed, DelegationAttemptCancelled, DelegationAttemptInterrupted:
		return true
	default:
		return false
	}
}

// RunBudgetUsage is the folded actual usage of one child Run.
type RunBudgetUsage struct {
	ModelCalls   int   `json:"modelCalls"`
	ToolCalls    int   `json:"toolCalls"`
	Tokens       int64 `json:"tokens"`
	OutputTokens int64 `json:"outputTokens"`
	CostMicros   int64 `json:"costMicros"`
}

// DelegationAttemptReference identifies a reused attempt inside a generation.
type DelegationAttemptReference struct {
	ItemID       string `json:"itemId"`
	AttemptID    string `json:"attemptId"`
	Generation   int    `json:"generation"`
	ChildRunID   string `json:"childRunId"`
	ResultDigest string `json:"resultDigest,omitempty"`
}

// DelegationGeneration is one explicit execution round of a group.
type DelegationGeneration struct {
	ID                    string                       `json:"id"`
	GroupID               string                       `json:"groupId"`
	Generation            int                          `json:"generation"`
	Kind                  DelegationGenerationKind     `json:"kind"`
	Status                DelegationGenerationStatus   `json:"status"`
	RetrySelection        []string                     `json:"retrySelection"`
	ReusedAttempts        []DelegationAttemptReference `json:"reusedAttempts"`
	AuthorizationSnapshot json.RawMessage              `json:"authorizationSnapshot"`
	BudgetSnapshot        json.RawMessage              `json:"budgetSnapshot"`
	ClientRequestID       string                       `json:"clientRequestId"`
	CreatedAt             time.Time                    `json:"createdAt"`
	CompletedAt           *time.Time                   `json:"completedAt,omitempty"`
}

// DelegationAttempt is one child Run execution record.
type DelegationAttempt struct {
	ID               string                  `json:"id"`
	ItemID           string                  `json:"itemId"`
	Generation       int                     `json:"generation"`
	RetryOfAttemptID string                  `json:"retryOfAttemptId,omitempty"`
	ChildRunID       string                  `json:"childRunId"`
	Status           DelegationAttemptStatus `json:"status"`
	Terminal         *SubmitResult           `json:"terminal,omitempty"`
	ResultDigest     string                  `json:"resultDigest,omitempty"`
	ActualUsage      RunBudgetUsage          `json:"actualUsage"`
	ErrorCode        string                  `json:"errorCode,omitempty"`
	ErrorMessage     string                  `json:"errorMessage,omitempty"`
	CreatedAt        time.Time               `json:"createdAt"`
	FinishedAt       *time.Time              `json:"finishedAt,omitempty"`
}

// RetryDelegationInput is the explicit retry request. ExpectedGeneration must
// match the current group generation; selection is explicit; a budget increase
// requires a new visible authorization snapshot.
type RetryDelegationInput struct {
	ExpectedGeneration int                          `json:"expectedGeneration"`
	ItemIDs            []string                     `json:"itemIds"`
	BudgetOverrides    map[string]BudgetCeilingJSON `json:"budgetOverrides,omitempty"`
	ClientRequestID    string                       `json:"clientRequestId"`
}

// DeliveryEvent is a durable, replay-safe delivery projection fact.
type DeliveryEvent struct {
	EventID          int64           `json:"eventId"`
	SessionID        string          `json:"sessionId"`
	SourceKind       string          `json:"sourceKind"`
	SourceID         string          `json:"sourceId"`
	SourceGeneration int             `json:"sourceGeneration"`
	EventType        string          `json:"eventType"`
	Payload          json.RawMessage `json:"payload"`
	CreatedAt        time.Time       `json:"createdAt"`
}

// DelegationCompletion is the logical terminal fact of one handle/generation.
// It is a projection of terminal attempt facts, never an alternate execution
// or authorization state machine.
type DelegationCompletion struct {
	ID             string    `json:"id"`
	HandleID       string    `json:"handleId"`
	SessionID      string    `json:"sessionId"`
	Generation     int       `json:"generation"`
	Kind           string    `json:"kind"`
	ResultJSON     string    `json:"result"`
	ResultDigest   string    `json:"resultDigest"`
	Sequence       int       `json:"sequence"`
	DeliveryStatus string    `json:"deliveryStatus"`
	CreatedAt      time.Time `json:"createdAt"`
}

// DelegationInputCommand is the explicit continuation request for one item.
// ExpectedGeneration must match the current group generation; the source
// attempt must be the current selected attempt of the item.
type DelegationInputCommand struct {
	SourceAttemptID    string             `json:"sourceAttemptId"`
	ExpectedGeneration int                `json:"expectedGeneration"`
	Text               string             `json:"text"`
	Budget             *BudgetCeilingJSON `json:"budget,omitempty"`
	ClientRequestID    string             `json:"clientRequestId"`
}

// DelegationApprovalRequest is a durable, parent-independent authorization for
// a delegation retry budget increase. It is separate from tool-approval
// checkpoints because the original parent may already be terminal.
type DelegationApprovalRequest struct {
	ID          string          `json:"id"`
	GroupID     string          `json:"groupId"`
	Generation  int             `json:"generation"`
	Kind        string          `json:"kind"`
	ParentRunID string          `json:"parentRunId"`
	SessionID   string          `json:"sessionId"`
	Status      string          `json:"status"`
	ItemsJSON   json.RawMessage `json:"items"`
	RequestedAt time.Time       `json:"requestedAt"`
	ResolvedAt  *time.Time      `json:"resolvedAt,omitempty"`
}

// DelegationAttemptSummary is the parent-visible projection of one attempt.
// It intentionally excludes the private transcript and credentials.
type DelegationAttemptSummary struct {
	AttemptID    string                  `json:"attemptId"`
	Generation   int                     `json:"generation"`
	ChildRunID   string                  `json:"childRunId"`
	Status       DelegationAttemptStatus `json:"status"`
	Result       *SubmitResult           `json:"result,omitempty"`
	ResultDigest string                  `json:"resultDigest,omitempty"`
	Usage        RunBudgetUsage          `json:"usage"`
	ErrorCode    string                  `json:"errorCode,omitempty"`
}

// DelegationInspectionItem is one logical item with its full attempt history.
type DelegationInspectionItem struct {
	ItemID   string                     `json:"itemId"`
	Name     string                     `json:"name"`
	Status   DelegationItemStatus       `json:"status"`
	Attempts []DelegationAttemptSummary `json:"attempts"`
}

// DelegationInspection is the parent-visible, read-only group projection used
// by the nested activity UI and the generation inspection API.
type DelegationInspection struct {
	Group             DelegationGroup            `json:"group"`
	CurrentGeneration int                        `json:"currentGeneration"`
	Items             []DelegationInspectionItem `json:"items"`
	Generations       []DelegationGeneration     `json:"generations"`
	PendingApproval   *DelegationApprovalRequest `json:"pendingApproval,omitempty"`
	ValidActions      []string                   `json:"validActions"`
}
