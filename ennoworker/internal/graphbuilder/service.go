package graphbuilder

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
)

//go:embed skill/SKILL.md
var skillPrompt string

type CompleteFunc func(ctx context.Context, modelProfileID, systemPrompt, userPrompt string) (string, error)

func (f CompleteFunc) Complete(ctx context.Context, modelProfileID, systemPrompt, userPrompt string) (string, error) {
	return f(ctx, modelProfileID, systemPrompt, userPrompt)
}

type Completer interface {
	Complete(context.Context, string, string, string) (string, error)
}

// ValidatorFactory builds the publish validator for one Graph. The Builder
// reports its verdict; it never blocks Apply, because a draft may legitimately
// be unpublishable.
type ValidatorFactory func(graphID string) *agentflow.Validator

type Service struct {
	DB        *sql.DB
	Sources   *globalsource.Store
	Completer Completer
	// ValidatorFactory supplies the same validator publish runs, so a proposal
	// and a publish of the same definition report the same publish verdict.
	// A nil factory leaves every proposal's publish report "unavailable"
	// instead of silently claiming the draft is publishable.
	ValidatorFactory ValidatorFactory
}

type Message struct {
	ID        string    `json:"id"`
	GraphID   string    `json:"graphId"`
	Ordinal   int       `json:"ordinal"`
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"createdAt"`
}

type Operation struct {
	Kind        string           `json:"kind"`
	TaskID      string           `json:"taskId,omitempty"`
	Task        *domain.FlowTask `json:"task,omitempty"`
	Depends     []string         `json:"depends,omitempty"`
	Name        *string          `json:"name,omitempty"`
	Description *string          `json:"description,omitempty"`
}

type Proposal struct {
	ID         string      `json:"id"`
	GraphID    string      `json:"graphId"`
	BaseDigest string      `json:"baseDigest"`
	Operations []Operation `json:"operations"`
	Summary    string      `json:"summary"`
	Status     string      `json:"status"`
	// Diagnostics are the Apply blockers: an unparseable draft or a broken
	// topology. They are the only gate on Apply.
	Diagnostics []string `json:"diagnostics"`
	// PublishDiagnostics is the publish verdict for the post-proposal
	// definition. It never blocks Apply; a draft may legitimately be
	// unpublishable (no budget yet, a dependency the user has not added, a Hero
	// not published yet).
	PublishDiagnostics []agentflow.ValidationDiagnostic `json:"publishDiagnostics,omitempty"`
	// PublishDiagnosticsUnavailable is set when the publish validator could not
	// run, so an empty PublishDiagnostics can never be read as "no problems".
	PublishDiagnosticsUnavailable string    `json:"publishDiagnosticsUnavailable,omitempty"`
	CreatedAt                     time.Time `json:"createdAt"`
}

type Thread struct {
	GraphID        string    `json:"graphId"`
	ModelProfileID string    `json:"modelProfileId,omitempty"`
	Messages       []Message `json:"messages"`
	Proposal       *Proposal `json:"proposal,omitempty"`
}

func (s *Service) GetThread(ctx context.Context, graphID string) (*Thread, error) {
	if s.DB == nil {
		return s.getFileThread(graphID)
	}
	thread := &Thread{GraphID: graphID, Messages: []Message{}}
	_ = s.DB.QueryRowContext(ctx, `SELECT model_profile_id FROM graph_builder_threads WHERE graph_id=?`, graphID).Scan(&thread.ModelProfileID)
	rows, err := s.DB.QueryContext(ctx, `SELECT id,ordinal,hero,content,created_at FROM graph_builder_messages WHERE graph_id=? ORDER BY ordinal`, graphID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var message Message
		var created string
		message.GraphID = graphID
		if err := rows.Scan(&message.ID, &message.Ordinal, &message.Role, &message.Content, &created); err != nil {
			return nil, err
		}
		message.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		thread.Messages = append(thread.Messages, message)
	}
	proposal, err := s.pendingProposal(ctx, graphID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	thread.Proposal = proposal
	return thread, rows.Err()
}

func (s *Service) Send(ctx context.Context, graphID, modelProfileID, instruction string) (*Thread, error) {
	if s.DB == nil {
		return s.sendFile(ctx, graphID, modelProfileID, instruction)
	}
	instruction = strings.TrimSpace(instruction)
	if instruction == "" || modelProfileID == "" {
		return nil, fmt.Errorf("modelProfileId and instruction are required")
	}
	if s.Completer == nil {
		return nil, fmt.Errorf("Graph Builder model service is unavailable")
	}
	definition, digest, err := s.Sources.ReadGraphDefinition(graphID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO graph_builder_threads(graph_id,model_profile_id,created_at,updated_at)
		VALUES(?,?,?,?) ON CONFLICT(graph_id) DO UPDATE SET model_profile_id=excluded.model_profile_id,updated_at=excluded.updated_at`,
		graphID, modelProfileID, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if err := s.appendMessage(ctx, graphID, "user", instruction, now); err != nil {
		return nil, err
	}
	graphJSON, _ := json.MarshalIndent(definition, "", "  ")
	response, err := s.Completer.Complete(ctx, modelProfileID, skillPrompt, "Current Graph:\n"+string(graphJSON)+"\n\nUser instruction:\n"+instruction)
	if err != nil {
		return nil, err
	}
	var output struct {
		Message    string      `json:"message"`
		Operations []Operation `json:"operations"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(response)), &output); err != nil {
		return nil, fmt.Errorf("Graph Builder returned invalid JSON: %w", err)
	}
	if strings.TrimSpace(output.Message) == "" {
		return nil, fmt.Errorf("Graph Builder response requires a message")
	}
	if err := s.appendMessage(ctx, graphID, "assistant", output.Message, time.Now().UTC()); err != nil {
		return nil, err
	}

	diagnostics := validateOperations(definition, output.Operations)
	publishDiagnostics, publishUnavailable := s.publishReportFor(ctx, graphID, definition, output.Operations)
	operationsJSON, _ := json.Marshal(output.Operations)
	diagnosticsJSON, _ := json.Marshal(proposalDiagnostics{
		Apply: diagnostics, Publish: publishDiagnostics, Unavailable: publishUnavailable,
	})
	if _, err := s.DB.ExecContext(ctx, `UPDATE graph_builder_proposals SET status='superseded' WHERE graph_id=? AND status='pending'`, graphID); err != nil {
		return nil, err
	}
	if len(output.Operations) > 0 {
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO graph_builder_proposals
			(id,graph_id,base_digest,operations_json,summary,status,diagnostics_json,created_at)
			VALUES(?,?,?,?,?,'pending',?,?)`, uuid.NewString(), graphID, digest, string(operationsJSON), output.Message, string(diagnosticsJSON), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return nil, err
		}
	}
	return s.GetThread(ctx, graphID)
}

func (s *Service) Apply(ctx context.Context, graphID, proposalID string) (*domain.FlowDefinition, string, error) {
	if s.DB == nil {
		return s.applyFile(ctx, graphID, proposalID)
	}
	proposal, err := s.pendingProposal(ctx, graphID)
	if err != nil {
		return nil, "", err
	}
	if proposal.ID != proposalID {
		return nil, "", fmt.Errorf("proposal is no longer pending")
	}
	if len(proposal.Diagnostics) > 0 {
		return nil, "", fmt.Errorf("proposal is invalid: %s", proposal.Diagnostics[0])
	}
	definition, digest, err := s.Sources.UpdateGraphDefinition(graphID, proposal.BaseDigest, func(definition *domain.FlowDefinition) error {
		// Refuse before the rewrite: applyOperations then DefinitionToYAML would
		// silently delete a key the parser dropped from graph.yaml.
		if err := UnknownTaskKeys(definition); err != nil {
			return err
		}
		applyOperations(definition, proposal.Operations)
		return nil
	})
	if err != nil {
		return nil, digest, err
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE graph_builder_proposals SET status='applied',applied_at=? WHERE id=? AND status='pending'`, time.Now().UTC().Format(time.RFC3339Nano), proposalID); err != nil {
		return nil, digest, err
	}
	return definition, digest, nil
}

// publishValidationTimeout bounds the publish check a proposal carries. The
// verdict is a courtesy report: a check that takes longer than this must still
// yield a proposal, so the draft never waits on the validator.
const publishValidationTimeout = 5 * time.Second

// The Builder reports publish problems without gating Apply, so a check that
// could not run has to say so. An empty list alone would render as "publish
// will succeed" in the UI, which is exactly the claim this item fixes.
const (
	publishReportUnavailableNoFactory   = "this Worker does not run the publish validator for the Graph Builder, so the proposal was not checked against the publish rules"
	publishReportUnavailableNoValidator = "the publish validator is unavailable (the model catalog is down), so the proposal was not checked against the publish rules"
)

// proposalDiagnostics is the persisted diagnostics blob for a SQL-backed
// proposal. The column historically held a bare []string of Apply blockers; the
// envelope carries the publish report without a schema change, and the reader
// still accepts the bare array.
type proposalDiagnostics struct {
	Apply       []string                         `json:"apply"`
	Publish     []agentflow.ValidationDiagnostic `json:"publish,omitempty"`
	Unavailable string                           `json:"publishUnavailable,omitempty"`
}

func decodeProposalDiagnostics(raw string) ([]string, []agentflow.ValidationDiagnostic, string) {
	if strings.TrimSpace(raw) == "" {
		return []string{}, nil, ""
	}
	var envelope proposalDiagnostics
	if err := json.Unmarshal([]byte(raw), &envelope); err == nil {
		if envelope.Apply == nil {
			// Diagnostics stays a JSON array on the wire, never null.
			envelope.Apply = []string{}
		}
		return envelope.Apply, envelope.Publish, envelope.Unavailable
	}
	// Legacy row: the column held the Apply blockers alone.
	apply := []string{}
	_ = json.Unmarshal([]byte(raw), &apply)
	return apply, nil, ""
}

// publishReportFor runs the publish validator on the post-proposal definition.
// It reports; it never decides whether the proposal may be applied.
func (s *Service) publishReportFor(ctx context.Context, graphID string,
	definition *domain.FlowDefinition, operations []Operation) ([]agentflow.ValidationDiagnostic, string) {
	if s.ValidatorFactory == nil {
		return nil, publishReportUnavailableNoFactory
	}
	validator := s.ValidatorFactory(graphID)
	if validator == nil {
		return nil, publishReportUnavailableNoValidator
	}
	post := cloneDefinition(definition)
	applyOperations(post, operations)
	// cloneDefinition drops the parser's unknown-key record (json:"-"), but that
	// record is what publish reports as flow_task_unknown_field.
	if len(definition.UnknownTaskFields) > 0 {
		post.UnknownTaskFields = make(map[string][]string, len(definition.UnknownTaskFields))
		for name, fields := range definition.UnknownTaskFields {
			if _, kept := post.Tasks[name]; kept {
				post.UnknownTaskFields[name] = fields
			}
		}
	}
	// Publish reads graph.yaml, so the report has to run on the document Apply
	// would write: the round-trip normalises what only the parser fills in (an
	// empty task type is "hero"). Reporting on the pre-write struct would invent
	// diagnostics publish never emits.
	encoded, err := agentflow.DefinitionToYAML(post)
	if err != nil {
		return nil, "the draft does not round-trip through graph.yaml, so the proposal was not checked against the publish rules"
	}
	document, err := agentflow.ParseDefinition(encoded)
	if err != nil {
		return nil, "the draft does not round-trip through graph.yaml, so the proposal was not checked against the publish rules"
	}
	document.UnknownTaskFields = post.UnknownTaskFields
	result, err := runPublishValidation(ctx, validator, document)
	if err != nil {
		return nil, fmt.Sprintf("publish validation did not finish (%v), so the proposal was not checked against the publish rules", err)
	}
	if result == nil {
		return nil, "publish validation returned no verdict, so the proposal was not checked against the publish rules"
	}
	if len(result.Diagnostics) == 0 {
		return nil, ""
	}
	return append([]agentflow.ValidationDiagnostic(nil), result.Diagnostics...), ""
}

// runPublishValidation bounds the check in time and turns a validator panic
// into an error, so a broken resolver degrades one proposal's report instead of
// failing the request.
func runPublishValidation(ctx context.Context, validator *agentflow.Validator,
	definition *domain.FlowDefinition) (result *agentflow.ValidationResult, err error) {
	bounded, cancel := context.WithTimeout(ctx, publishValidationTimeout)
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			result, err = nil, fmt.Errorf("validator panicked: %v", recovered)
		}
	}()
	result = validator.Validate(bounded, definition)
	if deadlineErr := bounded.Err(); deadlineErr != nil {
		return nil, deadlineErr
	}
	return result, nil
}

func validateOperations(definition *domain.FlowDefinition, operations []Operation) []string {
	copy := cloneDefinition(definition)
	applyOperations(copy, operations)
	if _, err := agentflow.DefinitionToYAML(copy); err != nil {
		return []string{err.Error()}
	}
	if _, err := agentflow.TaskOrder(copy); err != nil {
		return []string{err.Error()}
	}
	return []string{}
}

func applyOperations(definition *domain.FlowDefinition, operations []Operation) {
	if definition.Tasks == nil {
		definition.Tasks = map[string]domain.FlowTask{}
	}
	for _, operation := range operations {
		switch operation.Kind {
		case "upsert_task":
			if operation.Task != nil {
				task := *operation.Task
				if existing, exists := definition.Tasks[operation.TaskID]; exists {
					task = mergeTask(existing, task)
				}
				definition.Tasks[operation.TaskID] = task
			}
		case "delete_task":
			delete(definition.Tasks, operation.TaskID)
			for id, task := range definition.Tasks {
				if len(task.Depends) == 0 {
					continue
				}
				kept := make([]string, 0, len(task.Depends))
				for _, dependency := range task.Depends {
					if dependency != operation.TaskID {
						kept = append(kept, dependency)
					}
				}
				task.Depends = kept
				definition.Tasks[id] = task
			}
		case "set_dependencies":
			task := definition.Tasks[operation.TaskID]
			task.Depends = append([]string(nil), operation.Depends...)
			definition.Tasks[operation.TaskID] = task
		case "update_graph":
			if operation.Name != nil {
				definition.Name = *operation.Name
			}
			if operation.Description != nil {
				definition.Description = *operation.Description
			}
		}
	}
}

// mergeTask applies a partial upsert_task proposal to the Task it names.
//
// The rule, for every field of domain.FlowTask:
//
//   - absent            -> keep the value the definition already has.
//   - present, non-empty -> replace it with the proposed value.
//   - present, empty    -> clear it, for the two kinds of field that can say so.
//
// "Absent" and "present but empty" are the same Go value for a string, a bool,
// a number or a pointer: a proposal has no way to write "hero: <nothing>" or
// "optional: false", so those fields only ever replace, and a field that must be
// cleared needs a dedicated operation kind (delete_task and set_dependencies are
// the existing examples; none is added here). Collections are the exception,
// because JSON tells them apart: an omitted list is nil, while an explicit `[]`
// decodes to a non-nil empty slice, and `{}` to a non-nil empty map. So
// `"acceptance": []` clears the acceptance clause and `"skills": []` unbinds
// every Skill, while omitting the field keeps both. domain.FlowTask's
// context_from is canonicalized on decode, so an explicitly empty contextFrom
// list cannot be expressed and always keeps.
//
// The reason the rule exists: a Builder proposal that only changes a Task's
// goal must not silently erase its acceptance clause, its writes scope or its
// fan-out. Before this merge, every omitted field was reset to its zero value
// and only `depends` survived.
func mergeTask(existing, incoming domain.FlowTask) domain.FlowTask {
	merged := existing
	if incoming.Hero != "" {
		merged.Hero = incoming.Hero
	}
	if incoming.Skills != nil {
		merged.Skills = incoming.Skills
	}
	if incoming.Goal != "" {
		merged.Goal = incoming.Goal
	}
	if incoming.Depends != nil {
		merged.Depends = incoming.Depends
	}
	if incoming.Type != "" {
		merged.Type = incoming.Type
	}
	if incoming.Command != "" {
		merged.Command = incoming.Command
	}
	if incoming.FanOut != nil {
		merged.FanOut = incoming.FanOut
	}
	if incoming.Budget != nil {
		merged.Budget = incoming.Budget
	}
	if incoming.Terminal != nil {
		merged.Terminal = incoming.Terminal
	}
	if incoming.Outputs != nil {
		merged.Outputs = incoming.Outputs
	}
	if incoming.Next != nil {
		merged.Next = incoming.Next
	}
	if incoming.Route != nil {
		merged.Route = incoming.Route
	}
	if incoming.Writes != nil {
		merged.Writes = incoming.Writes
	}
	if incoming.Acceptance != nil {
		merged.Acceptance = incoming.Acceptance
	}
	if incoming.ContextMode != "" {
		merged.ContextMode = incoming.ContextMode
	}
	if incoming.ContextFrom != nil {
		merged.ContextFrom = incoming.ContextFrom
	}
	if incoming.Retry != nil {
		merged.Retry = incoming.Retry
	}
	if incoming.TimeoutMS != 0 {
		merged.TimeoutMS = incoming.TimeoutMS
	}
	if incoming.Optional {
		merged.Optional = true
	}
	return merged
}

func cloneDefinition(definition *domain.FlowDefinition) *domain.FlowDefinition {
	encoded, _ := json.Marshal(definition)
	var copy domain.FlowDefinition
	_ = json.Unmarshal(encoded, &copy)
	if copy.Tasks == nil {
		copy.Tasks = map[string]domain.FlowTask{}
	}
	return &copy
}

func (s *Service) appendMessage(ctx context.Context, graphID, hero, content string, created time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO graph_builder_messages(id,graph_id,ordinal,hero,content,created_at)
		VALUES(?,?,COALESCE((SELECT MAX(ordinal)+1 FROM graph_builder_messages WHERE graph_id=?),1),?,?,?)`,
		uuid.NewString(), graphID, graphID, hero, content, created.Format(time.RFC3339Nano))
	return err
}

func (s *Service) pendingProposal(ctx context.Context, graphID string) (*Proposal, error) {
	proposal := &Proposal{GraphID: graphID}
	var operationsJSON, diagnosticsJSON, created string
	err := s.DB.QueryRowContext(ctx, `SELECT id,base_digest,operations_json,summary,status,diagnostics_json,created_at
		FROM graph_builder_proposals WHERE graph_id=? AND status='pending' ORDER BY created_at DESC LIMIT 1`, graphID).
		Scan(&proposal.ID, &proposal.BaseDigest, &operationsJSON, &proposal.Summary, &proposal.Status, &diagnosticsJSON, &created)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(operationsJSON), &proposal.Operations)
	proposal.Diagnostics, proposal.PublishDiagnostics, proposal.PublishDiagnosticsUnavailable = decodeProposalDiagnostics(diagnosticsJSON)
	proposal.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	return proposal, nil
}
