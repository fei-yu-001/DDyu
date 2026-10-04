package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	egressapp "github.com/chenyme/grok2api/backend/internal/application/egress"
	accountdomain "github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/domain/audit"
	modeldomain "github.com/chenyme/grok2api/backend/internal/domain/model"
	infraegress "github.com/chenyme/grok2api/backend/internal/infra/egress"
	"github.com/chenyme/grok2api/backend/internal/infra/security"
)

const qualityProbeMaxStreamBytes = 4 << 20

type qualityProbeChatEvent struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			Reasoning        string `json:"reasoning"`
			ReasoningContent string `json:"reasoning_content"`
			ThinkingContent  string `json:"thinking_content"`
			ToolCalls        []struct {
				Index    int `json:"index"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens            int64 `json:"prompt_tokens"`
		CompletionTokens        int64 `json:"completion_tokens"`
		TotalTokens             int64 `json:"total_tokens"`
		CompletionTokensDetails struct {
			ReasoningTokens int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
}

func (s *Service) ProbeEgressQuality(ctx context.Context, nodeID uint64, input egressapp.QualityProbeInput) (egressapp.QualityProbeResult, error) {
	key, err := s.clientKeys.Get(ctx, input.ClientKeyID)
	if err != nil {
		return egressapp.QualityProbeResult{}, fmt.Errorf("读取质量探测 Client Key: %w", err)
	}
	if !key.IsAvailable(time.Now().UTC()) {
		return egressapp.QualityProbeResult{}, fmt.Errorf("质量探测 Client Key 已禁用或过期")
	}
	requestIDPart, err := security.NewOpaqueToken(12)
	if err != nil {
		return egressapp.QualityProbeResult{}, err
	}
	requestID := "quality_" + requestIDPart
	payload := map[string]any{
		"model":          input.Model,
		"messages":       []map[string]string{{"role": "user", "content": input.Prompt}},
		"stream":         true,
		"stream_options": map[string]bool{"include_usage": true},
		"max_tokens":     input.MaxOutputTokens,
	}
	if input.ToolCall {
		payload["messages"] = []map[string]string{
			{"role": "system", "content": QualityToolProbeSystem},
			{"role": "user", "content": QualityToolProbePrompt},
		}
		payload["tools"] = qualityToolProbeTools()
		payload["tool_choice"] = "auto"
		if input.MaxOutputTokens < QualityToolProbeMinOutputTokens {
			payload["max_tokens"] = QualityToolProbeMinOutputTokens
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return egressapp.QualityProbeResult{}, err
	}

	startedAt := time.Now()
	publicModel, ok := qualityProbeBuildPublicModel(input.Model)
	if !ok {
		return egressapp.QualityProbeResult{}, fmt.Errorf("%w: 质量探测模型必须属于 Grok Build", egressapp.ErrInvalidInput)
	}
	probeCtx := infraegress.WithQualityProbe(ctx)
	result, err := s.CreateChatCompletion(probeCtx, Input{
		RequestID: requestID, ClientKey: key, PublicModel: publicModel, Body: body,
		Streaming: true, Operation: audit.OperationChat, ForcedEgressNodeID: nodeID, ForcedAccountID: input.AccountID,
	})
	if err != nil {
		return egressapp.QualityProbeResult{}, normalizeQualityProbeRequestError(err)
	}
	defer result.Body.Close()

	usage := Usage{}
	responseID := ""
	errorCode := ""
	defer func() { result.Finalize(usage, responseID, errorCode) }()
	if result.StatusCode < http.StatusOK || result.StatusCode >= http.StatusMultipleChoices {
		errorCode = "quality_probe_upstream_error"
		body, _ := io.ReadAll(io.LimitReader(result.Body, 32<<10))
		return egressapp.QualityProbeResult{}, fmt.Errorf("质量探测上游返回 %d: %s", result.StatusCode, strings.TrimSpace(string(body)))
	}

	var firstGeneratedAt time.Time
	var visible strings.Builder
	tools := qualityToolProbeCalls{}
	chunkCount := 0
	totalBytes := 0
	terminal := false
	scanner := bufio.NewScanner(result.Body)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		totalBytes += len(line) + 1
		if totalBytes > qualityProbeMaxStreamBytes {
			errorCode = "quality_probe_response_too_large"
			return egressapp.QualityProbeResult{}, fmt.Errorf("质量探测响应超过 %d MiB", qualityProbeMaxStreamBytes>>20)
		}
		line = []byte(strings.TrimSpace(string(line)))
		if bytes.Equal(line, []byte(": grok2api-reasoning-start")) {
			if firstGeneratedAt.IsZero() {
				firstGeneratedAt = time.Now()
				if result.MarkFirstToken != nil {
					result.MarkFirstToken()
				}
			}
			continue
		}
		if !strings.HasPrefix(string(line), "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(string(line), "data:"))
		if payload == "[DONE]" {
			terminal = true
			break
		}
		var event qualityProbeChatEvent
		if json.Unmarshal([]byte(payload), &event) != nil {
			continue
		}
		if responseID == "" {
			responseID = event.ID
		}
		if event.Usage != nil {
			usage.Reported = true
			usage.InputTokens = event.Usage.PromptTokens
			usage.OutputTokens = event.Usage.CompletionTokens
			usage.ReasoningTokens = event.Usage.CompletionTokensDetails.ReasoningTokens
			usage.TotalTokens = event.Usage.TotalTokens
			usage.ResponseModel = event.Model
		}
		for _, choice := range event.Choices {
			delta := choice.Delta
			generated := qualityProbeHasGeneratedDelta(delta.Content, delta.Reasoning, delta.ReasoningContent, delta.ThinkingContent)
			if generated && firstGeneratedAt.IsZero() {
				firstGeneratedAt = time.Now()
				if result.MarkFirstToken != nil {
					result.MarkFirstToken()
				}
			}
			if delta.Content != "" {
				visible.WriteString(delta.Content)
				chunkCount++
			}
			for _, call := range delta.ToolCalls {
				if firstGeneratedAt.IsZero() {
					firstGeneratedAt = time.Now()
					if result.MarkFirstToken != nil {
						result.MarkFirstToken()
					}
				}
				tools.add(call.Index, call.Function.Name, call.Function.Arguments)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		errorCode = "quality_probe_stream_interrupted"
		return egressapp.QualityProbeResult{}, fmt.Errorf("读取质量探测流: %w", err)
	}
	if !terminal {
		errorCode = "quality_probe_stream_incomplete"
		return egressapp.QualityProbeResult{}, errors.New("质量探测流未正常结束")
	}

	completedAt := time.Now()
	text := visible.String()
	visibleCharacters := utf8.RuneCountInString(text)
	// Visible tokens are diagnostic only; TPS intentionally uses total output tokens to match the audit panel.
	visibleTokens := usage.OutputTokens - usage.ReasoningTokens
	if visibleTokens <= 0 && visibleCharacters > 0 {
		visibleTokens = int64((visibleCharacters + 3) / 4)
	}
	var firstTokenMS int64
	if !firstGeneratedAt.IsZero() {
		firstTokenMS = firstGeneratedAt.Sub(startedAt).Milliseconds()
	}
	durationMS := completedAt.Sub(startedAt).Milliseconds()
	var generationMS int64
	if !firstGeneratedAt.IsZero() {
		generationMS = audit.GenerationWindowMS(firstTokenMS, durationMS, usage.ReasoningTokens)
		if generationMS < 1 {
			generationMS = 1
		}
	}
	var outputTokensPerSecond float64
	if !firstGeneratedAt.IsZero() {
		outputTokensPerSecond = qualityProbeOutputTokensPerSecond(usage.OutputTokens, usage.ReasoningTokens, durationMS, firstTokenMS)
	}
	digest := sha256.Sum256([]byte(text))
	probe := egressapp.QualityProbeResult{
		RequestID: requestID, NodeID: nodeID, Model: input.Model, StatusCode: result.StatusCode,
		FirstTokenMS: firstTokenMS, DurationMS: durationMS, GenerationMS: generationMS,
		ChunkCount: chunkCount, OutputTokens: usage.OutputTokens, ReasoningTokens: usage.ReasoningTokens,
		VisibleTokens: visibleTokens, VisibleCharacters: visibleCharacters, OutputTokensPerSecond: outputTokensPerSecond,
		ExpectedMatched: egressapp.MatchExpected(text, input.Expected, input.MatchMode), ResponseSHA256: hex.EncodeToString(digest[:]),
		AnswerTail: qualityProbeAnswerTail(text),
	}
	if input.ToolCall {
		name, matched := tools.verdict()
		probe.ToolCallMode = true
		probe.ToolCalled = name != ""
		probe.ToolName = name
		probe.ToolArgsMatched = matched
		// In tool mode "expected" means: called the declared tool with the
		// exact path. A prose answer is the degraded shape even if it guesses.
		probe.ExpectedMatched = matched
	}
	return probe, nil
}

// QualityToolProbeSystem/QualityToolProbePrompt mimic a Grok CLI agent turn:
// the answer is only obtainable through the declared tool, and the path is
// fixed so the argument can be verified. Keep it natural — imperative
// "call the tool, don't answer in text" wording makes healthy grok-4.7
// accounts narrate the call as text ~half the time, which reads as degraded.
const (
	QualityToolProbeSystem          = "You are a coding agent working in the user's repository. Use tools to inspect files."
	QualityToolProbePrompt          = "What number is in probe/secret.txt?"
	QualityToolProbePath            = "probe/secret.txt"
	QualityToolProbeName            = "read_file"
	QualityToolProbeMinOutputTokens = 1024
)

func qualityToolProbeTools() []any {
	return []any{map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        QualityToolProbeName,
			"description": "Read a UTF-8 text file from the workspace and return its contents.",
			"parameters": map[string]any{
				"type":                 "object",
				"properties":           map[string]any{"path": map[string]any{"type": "string", "description": "Workspace-relative file path."}},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
		},
	}}
}

// qualityToolProbeCalls accumulates streamed chat tool_call deltas by index.
type qualityToolProbeCalls struct {
	names map[int]string
	args  map[int]*strings.Builder
}

func (c *qualityToolProbeCalls) add(index int, name, arguments string) {
	if c.names == nil {
		c.names = map[int]string{}
		c.args = map[int]*strings.Builder{}
	}
	if name != "" {
		c.names[index] = name
	}
	if c.args[index] == nil {
		c.args[index] = &strings.Builder{}
	}
	c.args[index].WriteString(arguments)
}

// verdict returns the first called tool name and whether any call was the
// expected read_file with the expected path.
func (c *qualityToolProbeCalls) verdict() (string, bool) {
	first := ""
	firstIndex := -1
	matched := false
	for index, name := range c.names {
		if firstIndex < 0 || index < firstIndex {
			first, firstIndex = name, index
		}
		if name != QualityToolProbeName {
			continue
		}
		var args struct {
			Path string `json:"path"`
		}
		if builder := c.args[index]; builder != nil && json.Unmarshal([]byte(builder.String()), &args) == nil {
			path := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(args.Path), "\\", "/"), "./")
			if path == QualityToolProbePath {
				matched = true
			}
		}
	}
	return first, matched
}

func qualityProbeBuildPublicModel(value string) (string, bool) {
	return modeldomain.NormalizePublicID(accountdomain.ProviderBuild, value)
}

func normalizeQualityProbeRequestError(err error) error {
	if errors.Is(err, ErrNoAvailableAccount) {
		return egressapp.ErrQualityProbeNoAccount
	}
	return err
}

func qualityProbeAnswerTail(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			if runes := []rune(line); len(runes) > 120 {
				return string(runes[:120])
			}
			return line
		}
	}
	return ""
}

func qualityProbeOutputTokensPerSecond(outputTokens, reasoningTokens, durationMS, firstTokenMS int64) float64 {
	return audit.OutputTokensPerSecond(outputTokens, reasoningTokens, firstTokenMS, durationMS)
}

func qualityProbeHasGeneratedDelta(content, reasoning, reasoningContent, thinkingContent string) bool {
	return content != "" || reasoning != "" || reasoningContent != "" || thinkingContent != ""
}
