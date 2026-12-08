package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
)

var (
	ErrSessionNotFound  = errors.New("session not found")
	ErrSessionRunActive = errors.New("session already has an active run")
	ErrRunNotFound      = errors.New("agent run not found")
	ErrInvalidRunState  = errors.New("invalid agent run state transition")
)

type EventPublisher interface {
	Publish(...domain.RunEvent)
}

type RunRepo struct {
	DB          *sql.DB
	Publisher   EventPublisher
	Providers   *ProviderRepo
	Models      *ModelRepo
	Policies    *fileconfig.PolicyStore
	HeroSources *globalsource.Store
	// SkillDigests is the optional Skill digest catalog observed at startup,
	// mapping Skill ID to loader ContentHash. When non-nil, freezing a Hero
	// config pins every preload Skill to its digest so later on-disk edits fail
	// closed instead of silently changing a published Hero's prompt. A nil
	// catalog keeps legacy/fixture behavior: preload refs stay unpinned.
	// It is the static fallback used when SkillCatalog is nil.
	SkillDigests map[string]string
	// SkillCatalog, when non-nil, resolves the Skill digest catalog at freeze
	// time instead of using the startup map in SkillDigests. Production wires
	// skills.DigestCatalog so a Skill created or edited on disk (through Ennote
	// or directly) pins correctly on the next freeze without a Worker restart.
	SkillCatalog func() map[string]string
}

func (r *RunRepo) SubmitTurn(ctx context.Context, input domain.SubmitTurnInput) (*domain.TurnSubmission, error) {
	return r.submitTurn(ctx, input, nil)
}

func (r *RunRepo) SubmitInvocation(ctx context.Context, input domain.SubmitInvocationInput) (*domain.TurnSubmission, error) {
	if input.Target.Kind != domain.InvocationTargetHero || strings.TrimSpace(input.Target.ObjectID) == "" ||
		strings.TrimSpace(input.Target.VersionID) == "" {
		return nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid, fmt.Errorf("a Hero object and version are required"))
	}
	if strings.TrimSpace(string(input.RequestedConfig)) != "" && string(input.RequestedConfig) != "null" && string(input.RequestedConfig) != "{}" {
		return nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
			fmt.Errorf("direct Hero invocation does not allow runtime model, permission, or loop config overrides"))
	}
	if input.Target.ContextMode != domain.InvocationContextRoom && input.Target.ContextMode != domain.InvocationContextFresh &&
		input.Target.ContextMode != domain.InvocationContextReplyTo {
		return nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid, fmt.Errorf("unsupported context mode %q", input.Target.ContextMode))
	}
	if input.Target.ContextMode == domain.InvocationContextReplyTo && len(input.Target.ReplyTo) == 0 {
		return nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid, fmt.Errorf("reply_to context requires message ids"))
	}
	return r.submitTurn(ctx, domain.SubmitTurnInput{
		SessionID: input.SessionID, ClientRequestID: input.ClientRequestID, BaseMessageID: input.BaseMessageID,
		Text: input.Text, Parts: input.Parts, RequestedConfig: input.RequestedConfig, Skills: input.Skills,
	}, &input.Target)
}

func (r *RunRepo) submitTurn(ctx context.Context, input domain.SubmitTurnInput, target *domain.HeroInvocationTarget) (*domain.TurnSubmission, error) {
	if strings.TrimSpace(input.ClientRequestID) == "" {
		return nil, fmt.Errorf("client request id is required")
	}
	if strings.TrimSpace(input.Text) == "" && len(input.Parts) == 0 {
		return nil, fmt.Errorf("turn content is required")
	}
	requestedConfig := input.RequestedConfig
	if len(requestedConfig) == 0 {
		requestedConfig = json.RawMessage(`{}`)
	}
	if !json.Valid(requestedConfig) {
		return nil, fmt.Errorf("requested config is not valid JSON")
	}

	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin submit turn: %w", err)
	}
	defer tx.Rollback()

	if existing, err := findSubmissionTx(ctx, tx, input.SessionID, input.ClientRequestID); err != nil {
		return nil, err
	} else if existing != nil {
		existing.Existing = true
		return existing, nil
	}

	var activeLeaf, activeBranch sql.NullString
	var sessionProjectID string
	if err := tx.QueryRowContext(ctx,
		`SELECT active_leaf_message_id,active_branch_id,project_id FROM sessions WHERE id = ? AND status = 'active'`, input.SessionID,
	).Scan(&activeLeaf, &activeBranch, &sessionProjectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrSessionNotFound
		}
		return nil, fmt.Errorf("load session: %w", err)
	}

	var activeRunKind sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT run_kind FROM agent_runs WHERE session_id = ? AND status IN ('queued', 'running', 'waiting_for_approval', 'waiting_delegation_admission', 'waiting_children') AND parent_run_id IS NULL LIMIT 1`,
		input.SessionID,
	).Scan(&activeRunKind); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("check active run: %w", err)
	}
	if activeRunKind.Valid {
		if activeRunKind.String == string(domain.RunKindContextCompaction) {
			return nil, ErrSessionCompacting
		}
		return nil, ErrSessionRunActive
	}
	activeBranchID, err := ensureActiveBranchTx(ctx, tx, input.SessionID, activeLeaf, activeBranch)
	if err != nil {
		return nil, err
	}

	commitFormat := domain.CommitFormatLegacyV1
	targetKind, targetObjectID, targetVersionID := "host", "", ""
	contextMode := domain.InvocationContextRoom
	replyTo := json.RawMessage(`[]`)
	speakerSnapshot := json.RawMessage(`{"kind":"host","displayName":"Host"}`)
	participantInstanceID := ""
	createParticipant := false
	inviteParticipant := false
	if target != nil {
		var handle, name, icon, color, positioning, configDigest string
		var definition domain.HeroDefinition
		if r.HeroSources != nil {
			resolved, err := r.resolveFileHero(ctx, target.ObjectID, target.VersionID)
			if err != nil {
				return nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid, err)
			}
			handle, name = resolved.Document.Handle, resolved.Document.Name
			icon, color, positioning = resolved.Document.Icon, resolved.Document.Color, resolved.Document.Positioning
			configDigest, definition = resolved.Revision.Digest, resolved.Definition
		} else {
			var writerSetting string
			if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='hosted_commit_format_version'`).Scan(&writerSetting); err != nil || writerSetting != "2" {
				return nil, domain.NewCodedError(domain.ErrorCommitFormatNotEnabled, fmt.Errorf("format 2 writer is not enabled"))
			}
			var definitionJSON string
			err := tx.QueryRowContext(ctx, `SELECT p.handle,p.name,p.icon,p.color,p.positioning,v.config_digest,v.definition_json
				FROM agent_profiles p JOIN agent_profile_versions v ON v.id=p.current_version_id
				WHERE p.id=? AND v.id=? AND p.object_kind='hero' AND p.status='active' AND v.status='published'
				AND (p.project_id IS NULL OR p.project_id=?)`, target.ObjectID, target.VersionID, sessionProjectID).
				Scan(&handle, &name, &icon, &color, &positioning, &configDigest, &definitionJSON)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid, fmt.Errorf("Hero target is unavailable or not published"))
			}
			if err != nil {
				return nil, fmt.Errorf("resolve Hero target: %w", err)
			}
			if err := json.Unmarshal([]byte(definitionJSON), &definition); err != nil {
				return nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid, fmt.Errorf("decode Hero target: %w", err))
			}
		}
		contextAllowed := false
		for _, allowed := range definition.ContextPolicy.AllowedModes {
			contextAllowed = contextAllowed || string(allowed) == string(target.ContextMode) ||
				(allowed == domain.HeroContextReply && target.ContextMode == domain.InvocationContextReplyTo)
		}
		if !contextAllowed {
			return nil, domain.NewCodedError(domain.ErrorInvocationTargetInvalid,
				fmt.Errorf("Hero does not allow %s context", target.ContextMode))
		}
		speakerSnapshot, err = json.Marshal(map[string]string{
			"kind": "hero", "objectId": target.ObjectID, "versionId": target.VersionID, "handle": handle,
			"displayName": name, "icon": icon, "color": color, "positioning": positioning, "configDigest": configDigest,
		})
		if err != nil {
			return nil, fmt.Errorf("encode Hero speaker snapshot: %w", err)
		}
		if len(target.ReplyTo) != 0 {
			replyTo, err = json.Marshal(target.ReplyTo)
			if err != nil {
				return nil, fmt.Errorf("encode reply targets: %w", err)
			}
		}
		commitFormat = domain.CommitFormatSpeakerV2
		targetKind, targetObjectID, targetVersionID = "hero", target.ObjectID, target.VersionID
		contextMode = target.ContextMode
		err = tx.QueryRowContext(ctx, `SELECT id FROM room_member_instances
			WHERE session_id=? AND hero_id=? AND hero_version_id=?`, input.SessionID, target.ObjectID, target.VersionID).
			Scan(&participantInstanceID)
		if errors.Is(err, sql.ErrNoRows) {
			participantInstanceID, createParticipant, inviteParticipant = uuid.NewString(), true, true
		} else if err != nil {
			return nil, fmt.Errorf("resolve Hero participant: %w", err)
		}
	}

	baseMessageID := input.BaseMessageID
	if baseMessageID == "" && activeLeaf.Valid {
		baseMessageID = activeLeaf.String
	}
	if input.BaseMessageID != "" && (!activeLeaf.Valid || input.BaseMessageID != activeLeaf.String) {
		return nil, ErrBranchPointNotActive
	}
	if baseMessageID != "" {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM messages WHERE id = ? AND session_id = ?`,
			baseMessageID, input.SessionID,
		).Scan(&exists); err != nil {
			return nil, fmt.Errorf("validate base message: %w", err)
		}
		if exists != 1 {
			return nil, fmt.Errorf("base message does not belong to session: %s", baseMessageID)
		}
	}
	if target == nil && baseMessageID != "" {
		// Host-only sessions stay format 1 so the Conversation Surface tool
		// timeline survives reload. Once the active lineage already contains a
		// format-2 (Hero) contribution, the room runs on the speaker-ledger
		// model and this Host turn must project other Speakers safely.
		var formatTwoAncestors int
		if err := tx.QueryRowContext(ctx, `WITH RECURSIVE chain(id,parent_message_id,run_id) AS (
			SELECT id,parent_message_id,run_id FROM messages WHERE id=? AND session_id=?
			UNION ALL SELECT m.id,m.parent_message_id,m.run_id FROM messages m JOIN chain c
			  ON m.id=c.parent_message_id WHERE m.session_id=?
		) SELECT COUNT(*) FROM chain WHERE run_id IN (SELECT id FROM agent_runs WHERE commit_format_version=2)`,
			baseMessageID, input.SessionID, input.SessionID).Scan(&formatTwoAncestors); err != nil {
			return nil, fmt.Errorf("inspect lineage format: %w", err)
		}
		if formatTwoAncestors != 0 {
			commitFormat = domain.CommitFormatSpeakerV2
		}
	}
	if target != nil && !inviteParticipant {
		var invitedOnLineage int
		if baseMessageID != "" {
			err := tx.QueryRowContext(ctx, `WITH RECURSIVE chain(id,parent_message_id) AS (
				SELECT id,parent_message_id FROM messages WHERE id=? AND session_id=?
				UNION ALL SELECT m.id,m.parent_message_id FROM messages m JOIN chain c ON m.id=c.parent_message_id
				WHERE m.session_id=?
			) SELECT COUNT(*) FROM chain c JOIN message_parts p ON p.message_id=c.id
			WHERE p.block_kind='room_control'
			AND json_extract(p.payload_json,'$.action')='participant_invited'
			AND json_extract(p.payload_json,'$.participantInstanceId')=?`, baseMessageID, input.SessionID,
				input.SessionID, participantInstanceID).Scan(&invitedOnLineage)
			if err != nil {
				return nil, fmt.Errorf("fold Hero participant invitation: %w", err)
			}
		}
		inviteParticipant = invitedOnLineage == 0
	}

	timestamp := time.Now().UTC()
	messageID := uuid.NewString()
	turnID := uuid.NewString()
	runID := uuid.NewString()
	parts, imageArtifactIDs, err := prepareUserPartsTx(ctx, tx, input.SessionID, input.Text, input.Parts)
	if err != nil {
		return nil, err
	}

	userParentMessageID := baseMessageID
	if createParticipant {
		if _, err := tx.ExecContext(ctx, `INSERT INTO room_member_instances
			(id,session_id,hero_id,hero_version_id,created_at) VALUES(?,?,?,?,?)`, participantInstanceID,
			input.SessionID, targetObjectID, targetVersionID, timestamp.Format(time.RFC3339Nano)); err != nil {
			return nil, fmt.Errorf("create Hero participant: %w", err)
		}
	}
	if inviteParticipant {
		inviteMessageID := uuid.NewString()
		inviteSeq, err := nextMessageSeq(ctx, tx, input.SessionID)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages
			(id,session_id,parent_message_id,role,status,speaker_kind,speaker_snapshot_json,
			 addressee_kind,visibility,originated_at,created_at,seq)
			 VALUES(?,?,?,'system','complete','system','{"kind":"system","displayName":"System"}',
			 'room','room_control',?,?,?)`, inviteMessageID, input.SessionID, nullableStr(baseMessageID),
			timestamp.Format(time.RFC3339Nano), timestamp.Format(time.RFC3339Nano), inviteSeq); err != nil {
			return nil, fmt.Errorf("insert participant invite: %w", err)
		}
		control := domain.ContentBlock{Kind: domain.ContentRoomControl, RoomControl: &domain.RoomControl{
			Action: "participant_invited", ParticipantInstanceID: participantInstanceID, ObjectID: targetObjectID,
			ObjectVersionID: targetVersionID, DisplaySnapshot: speakerSnapshot,
		}}
		if err := insertMessageParts(ctx, tx, inviteMessageID, []domain.ContentBlock{control}); err != nil {
			return nil, fmt.Errorf("insert participant invite content: %w", err)
		}
		userParentMessageID = inviteMessageID
	}
	messageSeq, err := nextMessageSeq(ctx, tx, input.SessionID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO messages (id, session_id, parent_message_id, role, status,
		 speaker_kind, speaker_snapshot_json, addressee_kind, addressee_object_id, addressee_version_id,
		 visibility, originated_at, created_at, seq)
		 VALUES (?, ?, ?, 'user', 'complete', 'user', '{"kind":"user","displayName":"You"}',
		 ?, ?, ?, 'public', ?, ?, ?)`,
		messageID, input.SessionID, nullableStr(userParentMessageID), targetKind, nullableStr(targetObjectID), nullableStr(targetVersionID),
		timestamp.Format(time.RFC3339Nano), timestamp.Format(time.RFC3339Nano), messageSeq,
	); err != nil {
		return nil, fmt.Errorf("insert user message: %w", err)
	}
	if err := insertMessageParts(ctx, tx, messageID, parts); err != nil {
		return nil, fmt.Errorf("insert user message parts: %w", err)
	}
	for _, artifactID := range imageArtifactIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET message_id=? WHERE id=? AND message_id IS NULL`, messageID, artifactID); err != nil {
			return nil, fmt.Errorf("link image artifact: %w", err)
		}
	}
	skillsJSON, err := encodeTurnSkills(input.Skills)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO turns
		 (id, session_id, client_request_id, user_message_id, base_message_id, status,
		 input_message_id, input_kind, target_kind, target_object_id, target_version_id,
		 target_participant_instance_id, context_mode, reply_to_json, skills_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, 'pending', ?, 'user_message', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		turnID, input.SessionID, input.ClientRequestID, messageID, nullableStr(baseMessageID), messageID,
		targetKind, nullableStr(targetObjectID), nullableStr(targetVersionID), nullableStr(participantInstanceID), contextMode,
		string(replyTo), skillsJSON, timestamp.Format(time.RFC3339Nano), timestamp.Format(time.RFC3339Nano),
	); err != nil {
		return nil, fmt.Errorf("insert turn: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO agent_runs
		 (id, turn_id, session_id, run_kind, base_message_id, attempt, status, requested_config_json,
		 effective_config_json, speaker_snapshot_json, root_run_id, execution_depth, publish_mode,
		 commit_format_version, context_snapshot_json, created_at)
		 VALUES (?, ?, ?, 'agent', ?, 1, 'queued', ?, '{}', ?, ?, 0, 'public_final', ?, '{}', ?)`,
		runID, turnID, input.SessionID, messageID, string(requestedConfig), string(speakerSnapshot), runID,
		commitFormat, timestamp.Format(time.RFC3339Nano),
	); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrSessionRunActive
		}
		return nil, fmt.Errorf("insert agent run: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE session_branches SET leaf_message_id=?,updated_at=?
		WHERE id=? AND session_id=?`, messageID, timestamp.Format(time.RFC3339Nano), activeBranchID, input.SessionID); err != nil {
		return nil, fmt.Errorf("update branch leaf: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sessions SET active_leaf_message_id = ?, updated_at = ? WHERE id = ? AND active_branch_id=?`,
		messageID, timestamp.Format(time.RFC3339Nano), input.SessionID, activeBranchID,
	); err != nil {
		return nil, fmt.Errorf("update session leaf: %w", err)
	}
	queuedPayload, _ := json.Marshal(map[string]string{"turnId": turnID, "userMessageId": messageID, "targetKind": targetKind})
	committedEvents, err := appendEventsTx(ctx, tx, runID, domain.PendingEvent{EventType: "run_queued", Payload: queuedPayload})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit submit turn: %w", err)
	}
	if r.Publisher != nil {
		r.Publisher.Publish(committedEvents...)
	}

	return &domain.TurnSubmission{
		TurnID: turnID, UserMessageID: messageID,
		Run: domain.AgentRun{
			ID: runID, TurnID: turnID, SessionID: input.SessionID, RunKind: domain.RunKindAgent, BaseMessageID: messageID, Attempt: 1,
			Status: domain.RunQueued, CommitFormatVersion: commitFormat, RootRunID: runID,
			ExecutionDepth: 0, PublishMode: domain.PublishPublicFinal,
			SpeakerSnapshot: speakerSnapshot, ContextSnapshot: json.RawMessage(`{}`),
			RequestedConfig: requestedConfig, EffectiveConfig: json.RawMessage(`{}`), CreatedAt: timestamp,
		},
		// Echo the selection on the fresh answer too: a client that compares a
		// replay against its original request needs the same field on both.
		Skills: input.Skills.IDs(),
	}, nil
}

func prepareUserPartsTx(ctx context.Context, tx *sql.Tx, sessionID, text string, requested []domain.ContentBlock) ([]domain.ContentBlock, []string, error) {
	parts := make([]domain.ContentBlock, 0, len(requested)+1)
	if strings.TrimSpace(text) != "" {
		parts = append(parts, domain.ContentBlock{Kind: domain.ContentText, Text: text})
	}
	parts = append(parts, requested...)
	artifactIDs := make([]string, 0)
	for index := range parts {
		switch parts[index].Kind {
		case domain.ContentText:
			if strings.TrimSpace(parts[index].Text) == "" {
				return nil, nil, fmt.Errorf("text content part cannot be empty")
			}
		case domain.ContentImage:
			if parts[index].Image == nil || strings.TrimSpace(parts[index].Image.ArtifactID) == "" {
				return nil, nil, fmt.Errorf("image content part requires artifactId")
			}
			var mime, sha, metadata string
			err := tx.QueryRowContext(ctx, `SELECT a.mime_type,a.sha256,a.metadata_json FROM artifacts a
				JOIN sessions s ON s.id=? WHERE a.id=? AND a.kind='image_attachment'
				AND a.project_id=s.project_id AND (a.session_id IS NULL OR a.session_id=s.id)`,
				sessionID, parts[index].Image.ArtifactID).Scan(&mime, &sha, &metadata)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil, domain.NewCodedError(domain.ErrorImageInvalid, fmt.Errorf("image artifact does not belong to session"))
			}
			if err != nil {
				return nil, nil, err
			}
			var dimensions struct {
				Width  int `json:"width"`
				Height int `json:"height"`
			}
			_ = json.Unmarshal([]byte(metadata), &dimensions)
			parts[index].Image = &domain.ImageRef{ArtifactID: parts[index].Image.ArtifactID,
				MIMEType: mime, SHA256: sha, Width: dimensions.Width, Height: dimensions.Height}
			artifactIDs = append(artifactIDs, parts[index].Image.ArtifactID)
		default:
			return nil, nil, fmt.Errorf("unsupported user content kind: %s", parts[index].Kind)
		}
	}
	return parts, artifactIDs, nil
}

// ParentOfRun returns the parent_run_id of a Run, or "" for a top-level Run.
func (r *RunRepo) ParentOfRun(ctx context.Context, runID string) (string, error) {
	var parent sql.NullString
	if err := r.DB.QueryRowContext(ctx, `SELECT parent_run_id FROM agent_runs WHERE id=?`, runID).Scan(&parent); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrRunNotFound
		}
		return "", err
	}
	return parent.String, nil
}

// runSubtreeSQL walks a Run tree and returns every non-terminal descendant,
// deepest first so a settlement can close children before the parents that own
// them. Recursion stops at a terminal Run: it holds no live work, and continuing
// through it would resurrect rows under a parent that already settled. The depth
// bound only guards a corrupt parent_run_id cycle, which must terminate instead
// of spinning; real delegation nests a handful of levels.
var runSubtreeSQL = `
	WITH RECURSIVE subtree(id, depth) AS (
		SELECT id, 0 FROM agent_runs WHERE id = ?
		UNION ALL
		SELECT child.id, subtree.depth + 1
		FROM agent_runs AS child JOIN subtree ON child.parent_run_id = subtree.id
		WHERE subtree.depth < 64 AND child.status IN ` + nonTerminalRunStatusesSQL + `
	)
	SELECT id FROM subtree WHERE depth > 0 ORDER BY depth DESC, id`

// OwnedRunSubtreeIDs returns every non-terminal Run below parentRunID — children,
// grandchildren, and deeper — before a cancel transition changes their durable
// status. Coordinator uses this snapshot to cancel the corresponding runtime
// contexts as part of the same user action.
//
// It is the whole subtree and not the direct children because a cancellation is
// one action: a grandchild still queued under a child parked in waiting_children
// is work the user asked to stop.
func (r *RunRepo) OwnedRunSubtreeIDs(ctx context.Context, parentRunID string) ([]string, error) {
	rows, err := r.DB.QueryContext(ctx, runSubtreeSQL, parentRunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *RunRepo) Get(ctx context.Context, runID string) (*domain.AgentRun, error) {
	row := r.DB.QueryRowContext(ctx, runSelect+` WHERE id = ?`, runID)
	run, err := scanAgentRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRunNotFound
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func (r *RunRepo) IsWaitingChildren(ctx context.Context, runID string) bool {
	var status string
	err := r.DB.QueryRowContext(ctx, `SELECT status FROM agent_runs WHERE id=?`, runID).Scan(&status)
	if err != nil {
		return false
	}
	return status == string(domain.RunWaitingChildren)
}

func (r *RunRepo) FindActiveBySession(ctx context.Context, sessionID string) (*domain.AgentRun, error) {
	run, err := scanAgentRun(r.DB.QueryRowContext(ctx, runSelect+
		` WHERE session_id=? AND status IN `+nonTerminalRunStatusesSQL+` AND parent_run_id IS NULL ORDER BY created_at DESC LIMIT 1`, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func (r *RunRepo) Claim(ctx context.Context, runID string) (*domain.AgentRun, error) {
	if err := r.transition(ctx, runID, domain.RunRunning, "run_started", nil, nil); err != nil {
		return nil, err
	}
	return r.Get(ctx, runID)
}

func (r *RunRepo) Succeed(ctx context.Context, runID string) error {
	return r.transition(ctx, runID, domain.RunSucceeded, "run_succeeded", nil, nil)
}

func (r *RunRepo) FinalizeSuccess(ctx context.Context, runID string, output domain.RunOutput) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin successful run finalization: %w", err)
	}
	defer tx.Rollback()

	var current domain.RunStatus
	var commitFormat domain.CommitFormatVersion
	var turnID, sessionID, parentMessageID, targetKind, speakerSnapshot string
	var targetObjectID, targetVersionID, participantInstanceID sql.NullString
	var activeLeaf, activeBranch sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT ar.status,ar.commit_format_version,ar.turn_id,ar.session_id,t.user_message_id,
		t.target_kind,t.target_object_id,t.target_version_id,t.target_participant_instance_id,ar.speaker_snapshot_json,
		s.active_leaf_message_id,s.active_branch_id FROM agent_runs ar
		JOIN turns t ON t.id=ar.turn_id JOIN sessions s ON s.id=ar.session_id WHERE ar.id=?`, runID).
		Scan(&current, &commitFormat, &turnID, &sessionID, &parentMessageID, &targetKind, &targetObjectID,
			&targetVersionID, &participantInstanceID, &speakerSnapshot, &activeLeaf, &activeBranch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRunNotFound
		}
		return fmt.Errorf("load run for finalization: %w", err)
	}
	if current == domain.RunSucceeded {
		return nil
	}
	if commitFormat != domain.CommitFormatLegacyV1 && commitFormat != domain.CommitFormatSpeakerV2 {
		return domain.NewCodedError(domain.ErrorCommitFormatNotEnabled,
			fmt.Errorf("run %s uses unsupported commit format %d", runID, commitFormat))
	}
	if commitFormat == domain.CommitFormatSpeakerV2 && r.HeroSources == nil {
		var writerSetting string
		if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='hosted_commit_format_version'`).Scan(&writerSetting); err != nil || writerSetting != "2" {
			return domain.NewCodedError(domain.ErrorCommitFormatNotEnabled, fmt.Errorf("format 2 writer is not enabled"))
		}
	}
	if !domain.CanTransitionRun(current, domain.RunSucceeded) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidRunState, current, domain.RunSucceeded)
	}
	if err := requireNoOwnedChildrenTx(ctx, tx, runID); err != nil {
		return fmt.Errorf("parent cannot finalize with owned children: %w", err)
	}
	if !activeLeaf.Valid || activeLeaf.String != parentMessageID || !activeBranch.Valid {
		return fmt.Errorf("%w: active branch moved before run finalization", ErrBranchPointNotActive)
	}
	activeBranchID := activeBranch.String

	timestamp := time.Now().UTC()
	var activeCalls int
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM model_calls WHERE run_id = ? AND status = 'started') +
		(SELECT COUNT(*) FROM tool_calls WHERE run_id = ? AND status = 'started')`, runID, runID).Scan(&activeCalls); err != nil {
		return fmt.Errorf("check active calls before success: %w", err)
	}
	if activeCalls != 0 {
		return fmt.Errorf("successful run still has %d active calls", activeCalls)
	}
	shadowMessages, transcriptDigest, err := AppendRunMessagesTx(ctx, tx, runID, commitFormat, output.Messages, timestamp)
	if err != nil {
		return err
	}
	messageIDs := make([]string, 0, len(output.Messages))
	assistantMessageID := ""
	finalAssistantIndex := -1
	for index := range output.Messages {
		if output.Messages[index].Role == domain.RoleAssistant {
			finalAssistantIndex = index
		}
	}
	if finalAssistantIndex < 0 {
		return fmt.Errorf("successful run has no complete assistant message")
	}
	if commitFormat == domain.CommitFormatSpeakerV2 {
		message := output.Messages[finalAssistantIndex]
		messageID := uuid.NewString()
		seq, err := nextMessageSeq(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		speakerKind := targetKind
		if speakerKind != string(domain.SpeakerHero) {
			speakerKind = string(domain.SpeakerHost)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages
			(id,session_id,parent_message_id,role,status,run_id,speaker_kind,speaker_object_id,
			 speaker_version_id,participant_instance_id,speaker_snapshot_json,addressee_kind,
			 visibility,originated_at,created_at,seq)
			VALUES(?,?,?,'assistant','complete',?,?,?,?,?,?,'room','public',?,?,?)`,
			messageID, sessionID, parentMessageID, runID, speakerKind, nullableNullString(targetObjectID),
			nullableNullString(targetVersionID), nullableNullString(participantInstanceID), speakerSnapshot,
			timestamp.Format(time.RFC3339Nano), timestamp.Format(time.RFC3339Nano), seq); err != nil {
			return fmt.Errorf("insert speaker-ledger message: %w", err)
		}
		if err := insertMessageParts(ctx, tx, messageID, message.Content); err != nil {
			return err
		}
		if err := linkToolResultArtifactsTx(ctx, tx, messageID, sessionID, runID, message.Content); err != nil {
			return err
		}
		parentMessageID, assistantMessageID = messageID, messageID
		messageIDs = append(messageIDs, messageID)
	} else {
		for index, message := range output.Messages {
			if message.Role != domain.RoleUser && message.Role != domain.RoleAssistant && message.Role != domain.RoleTool {
				return fmt.Errorf("unsupported projected message role: %s", message.Role)
			}
			messageID := uuid.NewString()
			visibility := domain.VisibilityLegacyExecution
			if index == finalAssistantIndex {
				visibility = domain.VisibilityPublic
			}
			seq, err := nextMessageSeq(ctx, tx, sessionID)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO messages
				(id, session_id, parent_message_id, role, status, run_id, speaker_kind,
				 speaker_snapshot_json, visibility, originated_at, created_at, seq)
				VALUES (?, ?, ?, ?, 'complete', ?, 'host', '{"kind":"host","displayName":"Host"}', ?, ?, ?, ?)`,
				messageID, sessionID, parentMessageID, message.Role, runID, visibility,
				timestamp.Format(time.RFC3339Nano), timestamp.Format(time.RFC3339Nano), seq); err != nil {
				return fmt.Errorf("insert projected message: %w", err)
			}
			if err := insertMessageParts(ctx, tx, messageID, message.Content); err != nil {
				return err
			}
			if err := linkToolResultArtifactsTx(ctx, tx, messageID, sessionID, runID, message.Content); err != nil {
				return err
			}
			parentMessageID = messageID
			messageIDs = append(messageIDs, messageID)
			if message.Role == domain.RoleAssistant {
				assistantMessageID = messageID
			}
		}
	}

	finishedAt := timestamp.Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE agent_runs SET status = 'succeeded',
		assistant_message_id = ?, finished_at = ?, error_code = NULL, error_message = NULL WHERE id = ?`,
		assistantMessageID, finishedAt, runID); err != nil {
		return fmt.Errorf("complete run: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE turns SET status = 'succeeded', updated_at = ? WHERE id = ?`,
		finishedAt, turnID); err != nil {
		return fmt.Errorf("complete turn: %w", err)
	}
	branchResult, err := tx.ExecContext(ctx, `UPDATE session_branches SET leaf_message_id=?,updated_at=?
		WHERE id=? AND session_id=? AND leaf_message_id=?`, parentMessageID, finishedAt,
		activeBranchID, sessionID, activeLeaf.String)
	if err != nil {
		return fmt.Errorf("advance branch leaf: %w", err)
	}
	if changed, _ := branchResult.RowsAffected(); changed != 1 {
		return fmt.Errorf("%w: active branch leaf changed", ErrBranchPointNotActive)
	}
	sessionResult, err := tx.ExecContext(ctx, `UPDATE sessions SET active_leaf_message_id=?,updated_at=?
		WHERE id=? AND active_branch_id=? AND active_leaf_message_id=?`, parentMessageID, finishedAt,
		sessionID, activeBranchID, activeLeaf.String)
	if err != nil {
		return fmt.Errorf("activate assistant message: %w", err)
	}
	if changed, _ := sessionResult.RowsAffected(); changed != 1 {
		return fmt.Errorf("%w: active session branch changed", ErrBranchPointNotActive)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE run_input_queue SET status = 'cancelled', cancelled_at = ?
		WHERE run_id = ? AND status = 'queued'`, finishedAt, runID); err != nil {
		return fmt.Errorf("cancel pending run inputs: %w", err)
	}
	messagePayload, _ := json.Marshal(map[string]any{
		"assistantMessageId": assistantMessageID, "messageIds": messageIDs,
	})
	transcriptPayload, _ := json.Marshal(map[string]any{
		"count": len(shadowMessages), "digest": transcriptDigest,
		"format": commitFormat, "shadow": commitFormat == domain.CommitFormatLegacyV1,
	})
	runPayload, _ := json.Marshal(map[string]any{"status": domain.RunSucceeded})
	telemetry, telemetryErr := r.buildRunTelemetryTx(ctx, tx, runID, finishedAt)
	if telemetryErr != nil {
		telemetry = domain.RunTelemetryPayload{Partial: true}
	}
	telemetryPayload, _ := json.Marshal(telemetry)
	committedEvents, err := appendEventsTx(ctx, tx, runID,
		domain.PendingEvent{EventType: "message_committed", Payload: messagePayload},
		domain.PendingEvent{EventType: "run_transcript_committed", Payload: transcriptPayload},
		domain.PendingEvent{EventType: "run_telemetry", Payload: telemetryPayload},
		domain.PendingEvent{EventType: "run_succeeded", Payload: runPayload},
	)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit successful run finalization: %w", err)
	}
	if r.Publisher != nil {
		r.Publisher.Publish(committedEvents...)
	}
	return nil
}

func linkToolResultArtifactsTx(ctx context.Context, tx *sql.Tx, messageID, sessionID, runID string,
	blocks []domain.ContentBlock) error {
	linked := make(map[string]struct{})
	for _, block := range blocks {
		if block.Kind != domain.ContentToolResult || block.ToolResult == nil {
			continue
		}
		for _, reference := range block.ToolResult.Artifacts {
			if _, duplicate := linked[reference.ArtifactID]; duplicate {
				return fmt.Errorf("artifact %s is referenced more than once in projected message", reference.ArtifactID)
			}
			linked[reference.ArtifactID] = struct{}{}
			var stored domain.ArtifactReference
			var artifactRunID, sourceToolCallID, metadataJSON string
			var currentMessageID sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT a.id,a.name,a.kind,a.mime_type,a.size_bytes,a.sha256,
				COALESCE(a.run_id,''),a.source_tool_call_id,a.metadata_json,a.message_id
				FROM artifacts a JOIN sessions s ON s.id=?
				WHERE a.id=? AND a.session_id=s.id AND a.project_id=s.project_id`, sessionID, reference.ArtifactID).Scan(
				&stored.ArtifactID, &stored.Name, &stored.Kind, &stored.MIMEType, &stored.SizeBytes, &stored.SHA256,
				&artifactRunID, &sourceToolCallID, &metadataJSON, &currentMessageID)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("artifact %s does not belong to projected session", reference.ArtifactID)
			}
			if err != nil {
				return fmt.Errorf("load projected artifact %s: %w", reference.ArtifactID, err)
			}
			var dimensions struct {
				Width  int `json:"width"`
				Height int `json:"height"`
			}
			_ = json.Unmarshal([]byte(metadataJSON), &dimensions)
			stored.Width, stored.Height = dimensions.Width, dimensions.Height
			if artifactRunID != runID || sourceToolCallID != block.ToolResult.ToolCallID || stored != reference {
				return fmt.Errorf("artifact %s provenance or metadata does not match projected reference", reference.ArtifactID)
			}
			if currentMessageID.Valid && currentMessageID.String != messageID {
				return fmt.Errorf("artifact %s is already linked to another message", reference.ArtifactID)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET message_id=? WHERE id=? AND (message_id IS NULL OR message_id=?)`,
				messageID, reference.ArtifactID, messageID); err != nil {
				return fmt.Errorf("link artifact %s: %w", reference.ArtifactID, err)
			}
		}
	}
	return nil
}

// requireNoOwnedChildrenTx fails when a Run still owns non-terminal children.
// Parents cannot terminalize while any child is live — the same five statuses
// cancellation walks, read from domain.NonTerminalRunStatuses rather than spelled
// out here, because a hand-written subset is how a parent came to be allowed to
// settle out from under a child parked in waiting_children.
func requireNoOwnedChildrenTx(ctx context.Context, tx *sql.Tx, runID string) error {
	var children int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_runs WHERE parent_run_id=?
		AND status IN `+nonTerminalRunStatusesSQL+``, runID).Scan(&children); err != nil {
		return err
	}
	if children != 0 {
		return fmt.Errorf("parent Run owns %d non-terminal children", children)
	}
	return nil
}

func (r *RunRepo) Fail(ctx context.Context, runID, code, message string) error {
	return r.transition(ctx, runID, domain.RunFailed, "run_failed", &code, &message)
}

// sqlStringPlaceholders renders ids as an IN list — "(?,?,?)" — and the
// arguments that fill it. The caller always passes at least the Run being
// cancelled, so the list is never empty.
func sqlStringPlaceholders(values []string) (string, []any) {
	marks := strings.TrimSuffix(strings.Repeat("?,", len(values)), ",")
	args := make([]any, 0, len(values))
	for _, value := range values {
		args = append(args, value)
	}
	return "(" + marks + ")", args
}

func (r *RunRepo) Cancel(ctx context.Context, runID string) error {
	// Structured concurrency: one cancellation settles the whole Run tree — every
	// non-terminal descendant, then the Run itself — in a single transaction.
	// Descendants go through applyTerminalTx so their approvals, attention rows,
	// active calls, and events settle in this same transaction, and their budget
	// reservations are reconciled here too. Over-cancellation is safe.
	//
	// A single generation was not enough. A grandchild queued under a child parked
	// in waiting_children stayed alive, that child's settlement then moved it back
	// to queued, and the work the user cancelled resumed and billed for it.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, runSubtreeSQL, runID)
	if err != nil {
		return err
	}
	descendantIDs := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		descendantIDs = append(descendantIDs, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var childEvents []domain.RunEvent
	for _, descendantID := range descendantIDs {
		events, err := cancelDescendantTx(ctx, tx, descendantID, now)
		if err != nil {
			return err
		}
		childEvents = append(childEvents, events...)
	}
	subtree := make([]string, 0, len(descendantIDs)+1)
	subtree = append(subtree, descendantIDs...)
	subtree = append(subtree, runID)
	placeholders, subtreeArgs := sqlStringPlaceholders(subtree)
	// Settle the cancelled Run's own delegation attempt when it is itself a
	// delegated child (direct pre-dispatch child cancellation). Without this, a
	// queued attempt remains and the sibling's settlement never settles the
	// generation, so no logical completion is created. Non-delegated runs have
	// no attempt row and this is a no-op.
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_item_attempts SET status='cancelled',finished_at=?,error_code='run_cancelled'
		WHERE child_run_id=? AND status IN ('queued','running')`, now, runID); err != nil {
		return err
	}
	// Delegation bookkeeping covers the same subtree. Items, groups, and
	// generations belonging to grandchildren would otherwise stay queued or
	// waiting_children, and the settlement path would keep scheduling a tree whose
	// every Run is cancelled.
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_items SET status='cancelled'
		WHERE child_run_id IN `+placeholders+` AND status IN ('pending','running')`, subtreeArgs...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_groups SET status='cancelled'
		WHERE parent_run_id IN `+placeholders+` AND status IN ('pending','waiting_children')`, subtreeArgs...); err != nil {
		return err
	}
	generationArgs := append([]any{now}, append(subtreeArgs, subtreeArgs...)...)
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_group_generations SET status='cancelled',completed_at=?
		WHERE group_id IN (SELECT id FROM delegation_groups WHERE parent_run_id IN `+placeholders+` AND status='cancelled')
		  AND status IN ('queued','running','awaiting_authorization')`, generationArgs...); err != nil {
		return err
	}
	// The cancelled Run terminalizes in this same transaction. Committing the
	// children first and the parent second left a window where a failure in the
	// second transaction cancelled every child while the parent kept running or
	// queued; both halves are one settlement, so they commit or roll back as one.
	parentEvents, err := r.transitionTx(ctx, tx, runID, domain.RunCancelled, "run_cancelled", nil, nil)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if r.Publisher != nil {
		events := make([]domain.RunEvent, 0, len(childEvents)+len(parentEvents))
		events = append(events, childEvents...)
		events = append(events, parentEvents...)
		r.Publisher.Publish(events...)
	}
	return nil
}

func (r *RunRepo) Interrupt(ctx context.Context, runID, message string) error {
	code := "worker_restarted"
	return r.transition(ctx, runID, domain.RunInterrupted, "run_interrupted", &code, &message)
}

// cancelDescendantTx settles one descendant of a cancelled Run: the status, the
// side effects that close with it, its cancellation events, its delegation
// attempt, and its budget reservation.
//
// runSubtreeSQL only returns non-terminal Runs, so every transition here is
// legal; the guards stay because an unexpected state must abort the whole tree
// cancel rather than leave half of it cancelled.
func cancelDescendantTx(ctx context.Context, tx *sql.Tx, runID, now string) ([]domain.RunEvent, error) {
	current, turnID, err := loadRunStateTx(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	if current == domain.RunCancelled {
		return nil, nil
	}
	if !domain.CanTransitionRun(current, domain.RunCancelled) {
		return nil, fmt.Errorf("%w: %s -> %s", ErrInvalidRunState, current, domain.RunCancelled)
	}
	callEvents, err := applyTerminalTx(ctx, tx, runID, turnID, domain.RunCancelled, nil, nil, now)
	if err != nil {
		return nil, err
	}
	pending := append(callEvents, runStatusEvent("run_cancelled", domain.RunCancelled, nil, nil))
	committed, err := appendEventsTx(ctx, tx, runID, pending...)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delegation_item_attempts SET status='cancelled',finished_at=?,error_code='run_cancelled'
		WHERE child_run_id=? AND status IN ('queued','running')`, now, runID); err != nil {
		return nil, err
	}
	if err := reconcileRootBudgetTx(ctx, tx, runID); err != nil {
		return nil, err
	}
	return committed, nil
}

func (r *RunRepo) RecoverActive(ctx context.Context) ([]string, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT id,status FROM agent_runs WHERE status IN `+nonTerminalRunStatusesSQL+` ORDER BY created_at`,
	)
	if err != nil {
		return nil, fmt.Errorf("list recoverable runs: %w", err)
	}
	var queued, running []string
	for rows.Next() {
		var id string
		var status domain.RunStatus
		if err := rows.Scan(&id, &status); err != nil {
			rows.Close()
			return nil, err
		}
		if status == domain.RunQueued {
			queued = append(queued, id)
		} else {
			running = append(running, id)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, id := range running {
		if err := r.Interrupt(ctx, id, "worker restarted during run execution"); err != nil {
			return nil, err
		}
	}
	return queued, nil
}

func findSubmissionTx(ctx context.Context, tx *sql.Tx, sessionID, requestID string) (*domain.TurnSubmission, error) {
	row := tx.QueryRowContext(ctx,
		runSelect+` JOIN turns t ON t.id = agent_runs.turn_id
		 WHERE t.session_id = ? AND t.client_request_id = ? ORDER BY agent_runs.attempt DESC LIMIT 1`,
		sessionID, requestID,
	)
	run, err := scanAgentRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var messageID, skillsJSON string
	if err := tx.QueryRowContext(ctx, `SELECT user_message_id, skills_json FROM turns WHERE id = ?`, run.TurnID).Scan(&messageID, &skillsJSON); err != nil {
		return nil, err
	}
	return &domain.TurnSubmission{TurnID: run.TurnID, UserMessageID: messageID, Run: run,
		Skills: decodeTurnSkillIDs(skillsJSON)}, nil
}

const runSelect = `SELECT agent_runs.id, agent_runs.turn_id, agent_runs.session_id, agent_runs.run_kind,
	agent_runs.base_message_id, agent_runs.attempt, agent_runs.status, agent_runs.assistant_message_id,
	agent_runs.retry_of_run_id, agent_runs.commit_format_version, agent_runs.system_prompt_snapshot_json,
	agent_runs.system_prompt_digest, agent_runs.parent_run_id, agent_runs.root_run_id,
	agent_runs.execution_depth, agent_runs.publish_mode,
	agent_runs.speaker_snapshot_json, agent_runs.context_snapshot_json, agent_runs.context_snapshot_digest,
	agent_runs.requested_config_json, agent_runs.effective_config_json, agent_runs.error_code, agent_runs.error_message,
	agent_runs.started_at, agent_runs.finished_at, agent_runs.created_at
	FROM agent_runs`

func scanAgentRun(row rowScanner) (domain.AgentRun, error) {
	var run domain.AgentRun
	var turnID, baseMessageID, assistantID, retryOfRunID, parentRunID, rootRunID, errorCode, errorMessage sql.NullString
	var startedAt, finishedAt sql.NullString
	var speakerSnapshot, contextSnapshot, requestedConfig, effectiveConfig, createdAt string
	var systemPromptSnapshot, systemPromptDigest string
	if err := row.Scan(
		&run.ID, &turnID, &run.SessionID, &run.RunKind, &baseMessageID, &run.Attempt, &run.Status,
		&assistantID, &retryOfRunID, &run.CommitFormatVersion, &systemPromptSnapshot, &systemPromptDigest,
		&parentRunID, &rootRunID, &run.ExecutionDepth, &run.PublishMode,
		&speakerSnapshot, &contextSnapshot, &run.ContextSnapshotDigest,
		&requestedConfig, &effectiveConfig, &errorCode, &errorMessage, &startedAt, &finishedAt, &createdAt,
	); err != nil {
		return run, err
	}
	if turnID.Valid {
		run.TurnID = turnID.String
	}
	if baseMessageID.Valid {
		run.BaseMessageID = baseMessageID.String
	}
	if assistantID.Valid {
		run.AssistantMessageID = &assistantID.String
	}
	if retryOfRunID.Valid {
		run.RetryOfRunID = retryOfRunID.String
	}
	if parentRunID.Valid {
		run.ParentRunID = parentRunID.String
	}
	if rootRunID.Valid {
		run.RootRunID = rootRunID.String
	}
	run.SpeakerSnapshot = json.RawMessage(speakerSnapshot)
	run.ContextSnapshot = json.RawMessage(contextSnapshot)
	if systemPromptDigest != "" {
		var snapshot domain.SystemPromptSnapshot
		if err := json.Unmarshal([]byte(systemPromptSnapshot), &snapshot); err != nil {
			return run, fmt.Errorf("decode frozen system prompt metadata: %w", err)
		}
		if snapshot.Digest != systemPromptDigest {
			return run, fmt.Errorf("frozen system prompt digest mismatch")
		}
		run.SystemPrompt = &domain.SystemPromptMetadata{
			Version: snapshot.Version, AgentProfileID: snapshot.AgentProfileID,
			PlatformVersion: snapshot.PlatformVersion, Digest: systemPromptDigest,
			SectionsDigest: snapshot.SectionsDigest, ComposedDigest: snapshot.ComposedDigest,
		}
	}
	if errorCode.Valid {
		run.ErrorCode = &errorCode.String
	}
	if errorMessage.Valid {
		run.ErrorMessage = &errorMessage.String
	}
	run.RequestedConfig = json.RawMessage(requestedConfig)
	run.EffectiveConfig = json.RawMessage(effectiveConfig)
	var err error
	run.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return run, err
	}
	if startedAt.Valid {
		value, parseErr := time.Parse(time.RFC3339Nano, startedAt.String)
		if parseErr != nil {
			return run, parseErr
		}
		run.StartedAt = &value
	}
	if finishedAt.Valid {
		value, parseErr := time.Parse(time.RFC3339Nano, finishedAt.String)
		if parseErr != nil {
			return run, parseErr
		}
		run.FinishedAt = &value
	}
	return run, nil
}

func turnStatusForRun(status domain.RunStatus) domain.TurnStatus {
	switch status {
	case domain.RunRunning:
		return domain.TurnRunning
	case domain.RunWaitingForApproval:
		return domain.TurnWaitingForApproval
	case domain.RunSucceeded:
		return domain.TurnSucceeded
	case domain.RunFailed:
		return domain.TurnFailed
	case domain.RunCancelled:
		return domain.TurnCancelled
	case domain.RunInterrupted:
		return domain.TurnInterrupted
	default:
		return domain.TurnPending
	}
}

// encodeTurnSkills stores the turn's Skill selection in a stable order, digests
// included, so the turn row and the frozen config agree on exactly which body
// the user attached. A blank id is a client bug, not a Skill, so it is dropped.
func encodeTurnSkills(refs domain.FrozenSkillRefs) (string, error) {
	normalized, err := domain.NormalizeFrozenSkills(refs)
	if err != nil {
		return "", domain.NewCodedError(domain.ErrorSkillNotFound, err)
	}
	if len(normalized) == 0 {
		return "[]", nil
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return "", fmt.Errorf("encode turn skills: %w", err)
	}
	return string(encoded), nil
}

// decodeTurnSkillIDs reads the stored selection back for a replay response. A
// malformed blob is reported as "no selection" here: the freeze is where a bad
// row must fail, and a replay must not hide an already-accepted turn.
func decodeTurnSkillIDs(encoded string) []string {
	if strings.TrimSpace(encoded) == "" || strings.TrimSpace(encoded) == "[]" {
		return nil
	}
	var refs domain.FrozenSkillRefs
	if err := json.Unmarshal([]byte(encoded), &refs); err != nil {
		var legacy []string
		if legacyErr := json.Unmarshal([]byte(encoded), &legacy); legacyErr != nil {
			return nil
		}
		return legacy
	}
	return refs.IDs()
}

// FindSubmission answers whether a client request id already produced a turn.
//
// The submit path needs this before it validates anything: a retry of an accepted
// turn must answer with that turn even if a Skill it named has since been
// removed from the catalog, because the decision to accept it was already made
// and the Run may already be executing.
func (r *RunRepo) FindSubmission(ctx context.Context, sessionID, clientRequestID string) (*domain.TurnSubmission, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(clientRequestID) == "" {
		return nil, nil
	}
	tx, err := r.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin find submission: %w", err)
	}
	defer tx.Rollback()
	return findSubmissionTx(ctx, tx, sessionID, clientRequestID)
}
