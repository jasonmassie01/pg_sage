package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/pg-sage/sidecar/internal/config"
)

// OpenAI-compatible wire types for tool calling.

type wireFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type wireToolCall struct {
	Extra    json.RawMessage `json:"extra_content,omitempty"`
	ID       string          `json:"id,omitempty"`
	Type     string          `json:"type"`
	Function wireFunction    `json:"function"`
}

type wireMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

type wireToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type wireTool struct {
	Type     string           `json:"type"`
	Function wireToolFunction `json:"function"`
}

type toolChatRequest struct {
	Model      string        `json:"model"`
	Messages   []wireMessage `json:"messages"`
	Tools      []wireTool    `json:"tools,omitempty"`
	ToolChoice string        `json:"tool_choice,omitempty"`
	MaxTokens  int           `json:"max_tokens,omitempty"`
	// Set by shaped (wire_compat.go) for models that need them.
	MaxCompletionTokens int    `json:"max_completion_tokens,omitempty"`
	ReasoningEffort     string `json:"reasoning_effort,omitempty"`
}

// startShaped is a request's starting wire shape and its JSON body.
func startShaped(
	cfg config.LLMConfig, req toolChatRequest, tools bool,
) (wireShape, []byte, error) {
	shape := requestShape(cfg, tools)
	body, err := marshalShaped(req, shape)
	if err != nil {
		return shape, nil, err
	}
	// The pre-flight size guard (llm-05) runs on the wire body, before
	// the throttle, the budgets or any I/O.
	return shape, body, preflight(cfg, estimateTokens(string(body)), req.MaxTokens)
}

// marshalShaped is the JSON body of the request in the given wire shape.
func marshalShaped(req toolChatRequest, shape wireShape) ([]byte, error) {
	body, err := json.Marshal(req.shaped(shape))
	if err != nil {
		return nil, fmt.Errorf("marshal tool request: %w", err)
	}
	return body, nil
}

// shaped returns the request in the given wire shape; the receiver keeps
// MaxTokens as the cap for budgeting.
func (r toolChatRequest) shaped(shape wireShape) toolChatRequest {
	if shape.completionTokens {
		r.MaxTokens, r.MaxCompletionTokens = 0, r.MaxTokens
	}
	r.ReasoningEffort = shape.effort
	return r
}

type toolChatResponse struct {
	Model       string `json:"model"`
	Fingerprint string `json:"system_fingerprint"`
	Choices     []struct {
		Message struct {
			Content   string         `json:"content"`
			ToolCalls []wireToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
		Details          struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
}

var emptyToolParameters = json.RawMessage(`{"type":"object","properties":{}}`)

func buildToolRequest(
	model string, msgs []Message, tools []ToolSpec, opts ToolOptions,
) toolChatRequest {
	req := toolChatRequest{
		Model:     model,
		Messages:  make([]wireMessage, 0, len(msgs)),
		MaxTokens: toolMaxTokens(model, opts),
	}
	for _, m := range msgs {
		wm := wireMessage{Role: m.Role, Content: m.Content,
			ToolCallID: m.ToolCallID}
		for _, tc := range m.ToolCalls {
			wm.ToolCalls = append(wm.ToolCalls, wireToolCall{ID: tc.ID,
				Type: "function", Function: wireFunction{Name: tc.Name,
					Arguments: string(tc.Arguments)}})
		}
		req.Messages = append(req.Messages, wm)
	}
	for _, t := range tools {
		params := t.Parameters
		if len(params) == 0 {
			params = emptyToolParameters
		}
		req.Tools = append(req.Tools, wireTool{Type: "function",
			Function: wireToolFunction{Name: t.Name,
				Description: t.Description, Parameters: params}})
	}
	if len(tools) > 0 {
		req.ToolChoice = string(opts.ToolChoice)
		if req.ToolChoice == "" {
			req.ToolChoice = string(ToolChoiceAuto)
		}
	}
	return req
}

// Review voters deliberately receive identical prompts. A separate reservation
// for each rank sample authorizes that voter, never a repeat within the same
// slot. The first voter uses the ordinary key. Neither the wire nor billing
// depends on the slot. Keep the bound in sync with Review's 1/3/5 runs.
func toolThrottleScope(ctx context.Context, call Budgeter) string {
	if voter, ok := call.(interface{ ReviewSample() int }); ok && PurposeOf(ctx) == PurposeReview {
		if n := voter.ReviewSample(); n >= 2 && n <= 5 {
			return fmt.Sprintf("tools/review/%d", n)
		}
	}
	return "tools"
}

// exchangeTools performs one budgeted, throttled provider exchange.
func (c *Client) exchangeTools(
	ctx, requestCtx context.Context, cfg config.LLMConfig,
	generation uint64, req toolChatRequest, tools []ToolSpec, call Budgeter,
) (ToolResult, error) {
	shape, body, err := startShaped(cfg, req, len(tools) > 0)
	if err != nil {
		return ToolResult{}, err
	}
	key := requestThrottleKey(cfg, toolThrottleScope(ctx, call), string(body))
	if err := c.acquireThrottle(key, cfg.CooldownSeconds); err != nil {
		return ToolResult{}, err
	}
	success := false
	defer func() { c.releaseThrottle(key, success) }()
	callHeld, reservation, err := c.holdToolBudget(ctx, cfg, call, body, req.MaxTokens)
	if err != nil {
		return ToolResult{}, err
	}
	reconciled := false
	defer func() {
		if !reconciled {
			c.releaseBudget(reservation)
			settleCall(call, callHeld, 0)
		}
	}()
	resp, err := c.postToolsAdapting(ctx, requestCtx, cfg, req, shape, len(tools) > 0)
	if err != nil {
		c.noteFailure(generation, err, false)
		if tokens := chargedFailure(ctx, err, body); tokens > 0 {
			c.reconcileBudget(reservation, tokens)
			settleCall(call, callHeld, tokens)
			reconciled = true
			return ToolResult{Tokens: tokens}, err
		}
		return ToolResult{}, err
	}
	if !c.generationCurrent(generation) {
		return ToolResult{}, fmt.Errorf("%w: reconfigured during request", ErrLLMDisabled)
	}
	c.recordSuccess()
	res := toolResult(resp, string(body))
	c.reconcileBudget(reservation, res.Tokens)
	settleCall(call, callHeld, res.Tokens)
	reconciled = true
	if err := c.finishToolResult(&res, resp, tools, generation); err != nil {
		return res, err
	}
	success = true
	return res, nil
}

func (c *Client) holdToolBudget(ctx context.Context, cfg config.LLMConfig,
	call Budgeter, body []byte, maximum int) (int, budgetReservation, error) {
	callHeld, err := reserveCall(call, estimateTokens(string(body))+maximum)
	if err != nil {
		return 0, budgetReservation{}, err
	}
	reservation, err := c.reserveBudget(cfg, maximum,
		externalReservation(string(body), "", maximum), ctx)
	if err != nil {
		settleCall(call, callHeld, 0)
		return 0, budgetReservation{}, err
	}
	return callHeld, reservation, nil
}

func chargedFailure(ctx context.Context, err error, body []byte) int {
	if question(ctx) == nil {
		return 0
	}
	return FailureTokens(err, estimateTokens(string(body)))
}

func toolResult(resp *toolChatResponse, body string) ToolResult {
	choice := resp.Choices[0]
	tokens := resp.Usage.TotalTokens
	if tokens <= 0 {
		tokens = estimateTokens(body, choice.Message.Content)
	}
	return ToolResult{Content: choice.Message.Content, Tokens: tokens,
		RevisionHash: responseRevision(resp.Model, resp.Fingerprint),
		FinishReason: choice.FinishReason, PromptTokens: resp.Usage.PromptTokens,
		CompletionTokens: resp.Usage.CompletionTokens,
		ReasoningTokens:  resp.Usage.Details.ReasoningTokens}
}

// toolMaxTokens is the completion cap of a tool call: the default
// normalization, or for a thinking model with an explicit reasoning
// allowance, the cap plus that allowance instead of the default reserve.
func toolMaxTokens(model string, opts ToolOptions) int {
	if opts.IncludeReasoningInMax {
		return opts.MaxTokens
	}
	if opts.ReasoningTokens <= 0 || !isThinkingModel(model) {
		return normalizedMaxTokens(model, opts.MaxTokens)
	}
	return normalizedMaxTokens("", opts.MaxTokens) + opts.ReasoningTokens
}

func (c *Client) finishToolResult(
	res *ToolResult, resp *toolChatResponse, tools []ToolSpec, generation uint64,
) error {
	calls, err := normalizeToolCalls(resp.Choices[0].Message.ToolCalls, tools)
	if err != nil {
		return err
	}
	if err := c.bindSignatures(calls, resp.Choices[0].Message.ToolCalls, generation); err != nil {
		return err
	}
	res.ToolCalls = calls
	if strings.TrimSpace(res.Content) == "" && len(calls) == 0 {
		return fmt.Errorf("%w (finish_reason=%s)", ErrEmptyResponse,
			res.FinishReason)
	}
	return nil
}

// postToolsAdapting sends the request, re-sending it only when the
// provider asks for another wire shape (wire_compat.go).
func (c *Client) postToolsAdapting(
	ctx, requestCtx context.Context, cfg config.LLMConfig, req toolChatRequest,
	shape wireShape, tools bool,
) (*toolChatResponse, error) {
	var out *toolChatResponse
	err := c.withAdaptation(cfg, shape, func(s wireShape) error {
		body, err := marshalShaped(req, s)
		if err != nil {
			return err
		}
		resp, err := c.postTools(ctx, requestCtx, cfg, body, s, tools)
		out = resp
		return err
	})
	return out, err
}

// postTools sends the request once: the tool path has no retry ladder,
// so a narration can fall back inside its own deadline. A 429 is
// ErrRateLimited; failures are classified as in Chat.
func (c *Client) postTools(
	ctx, requestCtx context.Context, cfg config.LLMConfig, body []byte,
	shape wireShape, tools bool,
) (*toolChatResponse, error) {
	reply, err := c.post(ctx, requestCtx, cfg, body, 1, "LLM tool request")
	if err != nil {
		return nil, err
	}
	if reply.status != http.StatusOK {
		return nil, c.statusError(cfg, shape, tools, reply)
	}
	var out toolChatResponse
	if err := json.Unmarshal(reply.body, &out); err != nil {
		return nil, malformed(fmt.Errorf("unmarshal tool response: %w", err))
	}
	if len(out.Choices) == 0 {
		return nil, malformed(fmt.Errorf("no choices in tool response"))
	}
	return &out, nil
}
