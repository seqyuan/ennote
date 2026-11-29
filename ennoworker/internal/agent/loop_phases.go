package agent

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// recordTruncatedToolCalls records the output_truncated event and a skipped
// result for every partial tool call, so the transcript shows why nothing ran
// and the model can re-issue the calls with complete arguments.
func (l *Loop) recordTruncatedToolCalls(ctx context.Context, input RunInput, iteration int,
	completion domain.Completion, messages, generated []domain.ChatMessage) ([]domain.ChatMessage, []domain.ChatMessage, error) {
	if err := l.appendEvent(ctx, input.RunID, "output_truncated", map[string]any{
		"iteration": iteration, "partialToolCallCount": len(completion.ToolCalls),
	}); err != nil {
		return messages, generated, err
	}
	if len(completion.ToolCalls) == 0 {
		return messages, generated, domain.NewCodedError(domain.ErrorModelOutputTruncated, errors.New("model text output was truncated"))
	}
	for _, call := range completion.ToolCalls {
		if call.ID == "" || call.Name == "" {
			return messages, generated, domain.NewCodedError(domain.ErrorModelProtocol, errors.New("truncated tool call is missing id or name"))
		}
	}
	for index, call := range completion.ToolCalls {
		result := domain.ToolResult{
			ToolCallID: call.ID, ToolName: call.Name, IsError: true,
			Content: "Tool not executed because the model output was truncated. Re-issue the call with complete arguments.",
		}
		if err := l.recordToolSkipped(ctx, input.RunID, iteration, index, call, result, "output_truncated"); err != nil {
			return messages, generated, err
		}
		toolMessage := domain.ChatMessage{Role: domain.RoleTool, Content: []domain.ContentBlock{{
			Kind: domain.ContentToolResult, ToolResult: &result,
		}}}
		messages = append(messages, toolMessage)
		generated = append(generated, toolMessage)
	}
	return messages, generated, nil
}

// recordTerminalSubmit records an intercepted submit_result as an executed
// tool so the child transcript is complete. It bypasses the dispatcher: the
// PreToolUse hooks and ToolPolicy never see submit_result (the terminal
// contract is gated separately by interceptSubmitResult), so the started and
// completed events are recorded here in one step.
func (l *Loop) recordTerminalSubmit(ctx context.Context, input RunInput, iteration int,
	completion domain.Completion, result *domain.SubmitResult, messages, generated []domain.ChatMessage) ([]domain.ChatMessage, []domain.ChatMessage, error) {
	l.SubmitResultGate.Result = result
	toolResult := domain.ToolResult{ToolCallID: completion.ToolCalls[0].ID, ToolName: "submit_result",
		Content: result.Summary, IsError: false}
	if l.BudgetController != nil {
		if err := l.BudgetController.AdmitToolCalls(ctx, input.RunID, 1); err != nil {
			return messages, generated, domain.NewCodedError(domain.ErrorDelegationBudgetExceeded, err)
		}
	}
	startID := uuid.NewString()
	if err := l.recordToolStarted(ctx, domain.ToolCallStart{
		ID: startID, RunID: input.RunID, Iteration: iteration, CallIndex: 0, Call: completion.ToolCalls[0],
	}); err != nil {
		return messages, generated, err
	}
	if err := l.recordToolCompleted(ctx, domain.ToolCallFinish{
		ID: startID, RunID: input.RunID, Iteration: iteration, CallIndex: 0,
		Call: completion.ToolCalls[0], Result: toolResult, Status: "completed", AttemptCount: 1,
	}); err != nil {
		return messages, generated, err
	}
	toolMessage := domain.ChatMessage{Role: domain.RoleTool, Content: []domain.ContentBlock{{
		Kind: domain.ContentToolResult, ToolResult: &toolResult,
	}}}
	messages = append(messages, toolMessage)
	generated = append(generated, toolMessage)
	return messages, generated, nil
}

// applyStopHook runs the Stop hook at a natural end. A hook may block and
// force continuation, bounded by maxStopHookBlocks consecutive blocks; any
// allow resets the counter. The returned bool is the new continueTurn.
func (l *Loop) applyStopHook(ctx context.Context, input RunInput, iteration int,
	messages, generated []domain.ChatMessage) ([]domain.ChatMessage, []domain.ChatMessage, bool, error) {
	if l.HookLife == nil {
		return messages, generated, false, nil
	}
	dec := l.HookLife.Stop(ctx, iteration, "natural")
	if !dec.Block {
		l.stopHookBlocks = 0
		return messages, generated, false, nil
	}
	l.stopHookBlocks++
	if l.stopHookBlocks > maxStopHookBlocks {
		// Hard cap: force end and record a durable event.
		if eventErr := l.appendEvent(context.WithoutCancel(ctx), input.RunID,
			"hook_stop_limit_reached", map[string]any{
				"iteration": iteration, "limit": maxStopHookBlocks,
			}); eventErr != nil {
			return messages, generated, false, eventErr
		}
		return messages, generated, false, nil
	}
	guidance := dec.Reason
	if guidance == "" {
		guidance = "Stop hook requested continuation."
	}
	messages = append(messages, domain.ChatMessage{
		Role:    domain.RoleUser,
		Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: guidance}},
	})
	generated = append(generated, messages[len(messages)-1])
	return messages, generated, true, nil
}
