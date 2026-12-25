package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/chenyme/grok2api/backend/internal/application/gateway"
	"github.com/chenyme/grok2api/backend/internal/pkg/neterror"
	"github.com/gin-gonic/gin"
)

type streamProtocol uint8

func copyStream(writer gin.ResponseWriter, source io.Reader, protocol streamProtocol, onFirstToken func()) (responseMetadata, error) {
	return copyStreamWithFallbackModel(writer, source, protocol, onFirstToken, "")
}
func copyStreamWithFallbackModel(writer gin.ResponseWriter, source io.Reader, protocol streamProtocol, onFirstToken func(), fallbackModel string) (responseMetadata, error) {
	inspector := &responseInspector{protocol: protocol, onFirstToken: onFirstToken}
	markerFilter := internalSSEMarkerFilter{enabled: protocol == streamProtocolChat || protocol == streamProtocolAnthropic}
	var compat responsesCompatState
	compat.model = strings.TrimSpace(fallbackModel)
	buffer := make([]byte, responseCopyBufferBytes)
	received := 0
	transferred := 0
	for {
		n, readErr := source.Read(buffer)
		if n > 0 {
			if received+n > maxStreamResponseTransferBytes {
				return inspector.Metadata(), fmt.Errorf("%w: 流式响应超过 %d MiB", errResponseTransferLimit, maxStreamResponseTransferBytes>>20)
			}
			received += n
			chunk := buffer[:n]
			if protocol == streamProtocolChat {
				// The internal reasoning marker is intentionally removed before
				// forwarding, but still counts as generation start.
				inspector.Inspect(chunk)
			}
			chunk = markerFilter.Filter(chunk, false)
			if protocol == streamProtocolResponses {
				chunk = rewriteResponsesStreamChunk(chunk, &compat)
			}
			if protocol != streamProtocolChat {
				// Inspect the actual downstream representation so compatibility
				// fields such as generated item IDs participate in timing and
				// output-observed classification.
				inspector.Inspect(chunk)
			}
			if transferred+len(chunk) > maxStreamResponseTransferBytes {
				return inspector.Metadata(), fmt.Errorf("%w: 流式响应超过 %d MiB", errResponseTransferLimit, maxStreamResponseTransferBytes>>20)
			}
			if len(chunk) > 0 {
				if err := setResponseWriteDeadline(writer); err != nil {
					return inspector.Metadata(), err
				}
				if _, err := writer.Write(chunk); err != nil {
					return inspector.Metadata(), err
				}
				writer.Flush()
				transferred += len(chunk)
			}
			inspector.markFirstTokenForwarded()
		}
		if readErr != nil {
			if tail := markerFilter.Filter(nil, true); len(tail) > 0 {
				if transferred+len(tail) > maxStreamResponseTransferBytes {
					return inspector.Metadata(), fmt.Errorf("%w: 流式响应超过 %d MiB", errResponseTransferLimit, maxStreamResponseTransferBytes>>20)
				}
				if err := setResponseWriteDeadline(writer); err != nil {
					return inspector.Metadata(), err
				}
				if _, err := writer.Write(tail); err != nil {
					return inspector.Metadata(), err
				}
				writer.Flush()
				transferred += len(tail)
			}
			if protocol == streamProtocolResponses {
				if tail := flushResponsesStreamTail(&compat); len(tail) > 0 {
					inspector.Inspect(tail)
					if transferred+len(tail) > maxStreamResponseTransferBytes {
						return inspector.Metadata(), fmt.Errorf("%w: 流式响应超过 %d MiB", errResponseTransferLimit, maxStreamResponseTransferBytes>>20)
					}
					if err := setResponseWriteDeadline(writer); err != nil {
						return inspector.Metadata(), err
					}
					if _, err := writer.Write(tail); err != nil {
						return inspector.Metadata(), err
					}
					writer.Flush()
					transferred += len(tail)
				}
			}
			inspector.Finish()
			inspector.markFirstTokenForwarded()
			terminalErr := inspector.TerminalError()
			if terminalErr == nil || errors.Is(terminalErr, errUpstreamStreamFailed) {
				return inspector.Metadata(), terminalErr
			}
			if errors.Is(readErr, io.EOF) {
				writeStreamAbortTrailer(writer, protocol, terminalErr, inspector.Metadata(), &compat, transferred)
				return inspector.Metadata(), terminalErr
			}
			writeStreamAbortTrailer(writer, protocol, readErr, inspector.Metadata(), &compat, transferred)
			return inspector.Metadata(), fmt.Errorf("%w: %w", errUpstreamStreamRead, readErr)
		}
	}
}
func writeStreamAbortTrailer(writer gin.ResponseWriter, protocol streamProtocol, cause error, meta responseMetadata, compat *responsesCompatState, transferred int) {
	trailer := streamAbortTrailer(protocol, cause, meta, compat)
	if len(trailer) == 0 || transferred+len(trailer) > maxStreamResponseTransferBytes {
		return
	}
	if err := setResponseWriteDeadline(writer); err != nil {
		return
	}
	if _, err := writer.Write(trailer); err == nil {
		writer.Flush()
	}
}
func streamAbortTrailer(protocol streamProtocol, cause error, meta responseMetadata, compat *responsesCompatState) []byte {
	code, message := "upstream_stream_interrupted", "上游流式响应中断"
	switch {
	case errors.Is(cause, neterror.ErrUpstreamStreamIdleTimeout):
		code, message = "upstream_stream_idle_timeout", "上游流式响应长时间无数据"
	case errors.Is(cause, errUpstreamStreamIncomplete):
		code, message = "upstream_stream_incomplete", "上游流式响应未完整结束"
	}
	switch protocol {
	case streamProtocolChat:
		payload, err := json.Marshal(map[string]any{
			"type": "error",
			"error": map[string]any{
				"code":    code,
				"message": message,
				"type":    "server_error",
			},
		})
		if err != nil {
			return []byte("data: [DONE]\n\n")
		}
		return []byte("data: " + string(payload) + "\n\ndata: [DONE]\n\n")
	case streamProtocolResponses:
		if compat == nil {
			compat = &responsesCompatState{}
		}
		compat.rememberFromMeta(meta)
		id := compat.ensureID()
		// Grok TUI 0.2.93 treats any response.incomplete as fatal
		// max_tokens_truncation (not retryable), ignoring incomplete_details.reason.
		// Stream aborts are transport failures — emit response.failed so the
		// client can retry instead of killing the turn.
		model := strings.TrimSpace(meta.Model)
		if model == "" {
			model = strings.TrimSpace(compat.model)
		}
		response := map[string]any{
			"id":           id,
			"object":       "response",
			"created_at":   compat.createdAt,
			"completed_at": compat.createdAt,
			"status":       "failed",
			"model":        model,
			"output":       []any{},
			"error": map[string]any{
				"code":    "server_error",
				"message": code + ": " + message,
			},
		}
		event := map[string]any{
			"type":            "response.failed",
			"id":              id,
			"sequence_number": meta.SequenceNumber + 1,
			"response":        response,
		}
		sanitizeResponsesEvent(event, compat)
		payload, err := json.Marshal(event)
		if err != nil {
			return nil
		}
		return []byte("event: response.failed\ndata: " + string(payload) + "\n\n")
	case streamProtocolAnthropic:
		payload, err := json.Marshal(map[string]any{
			"type":  "error",
			"error": map[string]any{"type": "api_error", "message": message},
		})
		if err != nil {
			return nil
		}
		return []byte("event: error\ndata: " + string(payload) + "\n\n")
	default:
		return nil
	}
}

type internalSSEMarkerFilter struct {
	enabled bool
	pending []byte
}

func (f *internalSSEMarkerFilter) Filter(chunk []byte, final bool) []byte {
	if !f.enabled {
		return chunk
	}
	f.pending = append(f.pending, chunk...)
	result := make([]byte, 0, len(f.pending))
	for {
		index, markerLength := nextInternalSSEMarker(f.pending)
		if index >= 0 {
			result = append(result, f.pending[:index]...)
			f.pending = f.pending[index+markerLength:]
			continue
		}
		if final {
			result = append(result, f.pending...)
			f.pending = nil
			return result
		}
		keep := 0
		for _, marker := range internalSSEMarkers {
			limit := min(len(f.pending), len(marker)-1)
			for size := limit; size > keep; size-- {
				if bytes.Equal(f.pending[len(f.pending)-size:], marker[:size]) {
					keep = size
					break
				}
			}
		}
		result = append(result, f.pending[:len(f.pending)-keep]...)
		f.pending = f.pending[len(f.pending)-keep:]
		return result
	}
}
func nextInternalSSEMarker(value []byte) (int, int) {
	index := -1
	length := 0
	for _, marker := range internalSSEMarkers {
		candidate := bytes.Index(value, marker)
		if candidate >= 0 && (index < 0 || candidate < index) {
			index = candidate
			length = len(marker)
		}
	}
	return index, length
}
func copyJSON(writer gin.ResponseWriter, source io.Reader, protocol streamProtocol) (responseMetadata, error) {
	buffer := make([]byte, responseCopyBufferBytes)
	metadataBody := make([]byte, 0, responseCopyBufferBytes)
	metadataComplete := true
	transferred := 0
	for {
		n, readErr := source.Read(buffer)
		if n > 0 {
			if transferred+n > maxJSONResponseTransferBytes {
				return responseMetadata{}, fmt.Errorf("%w: 非流式响应超过 %d MiB", errResponseTransferLimit, maxJSONResponseTransferBytes>>20)
			}
			chunk := buffer[:n]
			if err := setResponseWriteDeadline(writer); err != nil {
				return responseMetadata{}, err
			}
			if _, err := writer.Write(chunk); err != nil {
				return responseMetadata{}, err
			}
			transferred += n
			if metadataComplete {
				if len(metadataBody)+len(chunk) <= maxJSONMetadataInspectionBytes {
					metadataBody = append(metadataBody, chunk...)
				} else {
					metadataBody = nil
					metadataComplete = false
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				if transferred == 0 {
					return responseMetadata{}, neterror.ErrUpstreamResponseEmpty
				}
				if metadataComplete {
					return normalizeMetadataUsage(extractMetadata(metadataBody), protocol), nil
				}
				return responseMetadata{}, nil
			}
			return responseMetadata{Usage: gateway.Usage{OutputObserved: transferred > 0}}, readErr
		}
	}
}

type responseInspector struct {
	protocol        streamProtocol
	pending         []byte
	metadata        responseMetadata
	onFirstToken    func()
	firstTokenSeen  bool
	firstTokenReady bool
	terminalSuccess bool
	terminalFailure bool
}

var internalSSEMarkers = [][]byte{
	[]byte(reasoningStartSSEComment + "\n\n"),
	[]byte(reasoningEvidenceSSEComment + "\n\n"),
}

func (i *responseInspector) Inspect(chunk []byte) {
	i.pending = append(i.pending, chunk...)
	for {
		index := bytes.IndexByte(i.pending, '\n')
		if index < 0 {
			if len(i.pending) > maxStreamEventInspectionBytes {
				// The line has already been forwarded by copyStream. Treat an
				// oversized SSE data line as observed output conservatively so a
				// later idle timeout cannot misclassify a non-empty response and
				// apply the long empty-stream cooldown.
				if bytes.HasPrefix(bytes.TrimSpace(i.pending), []byte("data:")) {
					i.metadata.Usage.OutputObserved = true
				}
				i.pending = nil
			}
			return
		}
		line := bytes.TrimSpace(i.pending[:index])
		i.pending = i.pending[index+1:]
		if i.protocol == streamProtocolChat && bytes.Equal(line, []byte(reasoningStartSSEComment)) {
			i.observeReasoningStart()
			continue
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			value := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
			if containsGeneratedDelta(value, i.protocol) {
				i.metadata.Usage.OutputObserved = true
			}
			i.observeFirstToken(value)
			i.observeTerminal(value)
			if !bytes.Equal(value, []byte("[DONE]")) {
				metadata := extractMetadata(value)
				if hasUsageMetadata(metadata.Usage) {
					if metadata.Usage.ResponseModel == "" {
						metadata.Usage.ResponseModel = i.metadata.Model
					}
					i.metadata.Usage = mergeGatewayUsage(i.metadata.Usage, metadata.Usage)
				}
				if metadata.ResponseID != "" {
					i.metadata.ResponseID = metadata.ResponseID
				}
				if metadata.SequenceNumber > i.metadata.SequenceNumber {
					i.metadata.SequenceNumber = metadata.SequenceNumber
				}
				if metadata.Model != "" {
					i.metadata.Model = metadata.Model
					i.metadata.Usage.ResponseModel = metadata.Model
				}
				if metadata.cacheCreationInputTokens > 0 {
					i.metadata.cacheCreationInputTokens = metadata.cacheCreationInputTokens
				}
			}
		}
	}
}
func (i *responseInspector) Metadata() responseMetadata {
	return normalizeMetadataUsage(i.metadata, i.protocol)
}
func (i *responseInspector) observeReasoningStart() {
	if i.firstTokenSeen || i.firstTokenReady || i.onFirstToken == nil {
		return
	}
	i.firstTokenReady = true
}
func (i *responseInspector) observeFirstToken(data []byte) {
	if i.firstTokenSeen || i.firstTokenReady || i.onFirstToken == nil || len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return
	}
	if !containsGeneratedDelta(data, i.protocol) {
		return
	}
	i.firstTokenReady = true
}
func (i *responseInspector) markFirstTokenForwarded() {
	if i.firstTokenSeen || !i.firstTokenReady || i.onFirstToken == nil {
		return
	}
	i.firstTokenReady = false
	i.firstTokenSeen = true
	i.onFirstToken()
	i.onFirstToken = nil
}
func containsGeneratedDelta(data []byte, protocol streamProtocol) bool {
	switch protocol {
	case streamProtocolResponses:
		var event struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
			Item  struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			} `json:"item"`
		}
		if json.Unmarshal(data, &event) != nil {
			return false
		}
		switch event.Type {
		case "response.output_text.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.refusal.delta", "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
			return event.Delta != ""
		case "response.output_item.added":
			// Native Responses can stream an identified reasoning item with no
			// text delta when only encrypted_content is requested. That item is
			// still generation start; waiting for output_text kicks thinking
			// time out of the TPS denominator.
			return event.Item.Type == "reasoning" && event.Item.ID != ""
		}
	case streamProtocolChat:
		var event struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					Reasoning        string `json:"reasoning"`
					ReasoningContent string `json:"reasoning_content"`
					ThinkingContent  string `json:"thinking_content"`
					Refusal          string `json:"refusal"`
					ToolCalls        []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal(data, &event) != nil {
			return false
		}
		for _, choice := range event.Choices {
			delta := choice.Delta
			if delta.Content != "" || delta.Reasoning != "" || delta.ReasoningContent != "" || delta.ThinkingContent != "" || delta.Refusal != "" {
				return true
			}
			for _, call := range delta.ToolCalls {
				if call.Function.Arguments != "" {
					return true
				}
			}
		}
	case streamProtocolAnthropic:
		var event struct {
			Type         string `json:"type"`
			ContentBlock struct {
				Type string `json:"type"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		if json.Unmarshal(data, &event) != nil {
			return false
		}
		if event.Type == "content_block_start" {
			return event.ContentBlock.Type == "thinking"
		}
		if event.Type != "content_block_delta" {
			return false
		}
		switch event.Delta.Type {
		case "text_delta":
			return event.Delta.Text != ""
		case "thinking_delta":
			return event.Delta.Thinking != ""
		case "input_json_delta":
			return event.Delta.PartialJSON != ""
		}
	}
	return false
}
func normalizeMetadataUsage(metadata responseMetadata, protocol streamProtocol) responseMetadata {
	if protocol != streamProtocolAnthropic {
		return metadata
	}
	inputTokens := saturatingUsageSum(metadata.Usage.InputTokens, metadata.Usage.CachedInputTokens, metadata.cacheCreationInputTokens)
	metadata.Usage.InputTokens = inputTokens
	metadata.Usage.TotalTokens = saturatingUsageSum(inputTokens, metadata.Usage.OutputTokens)
	return metadata
}
func saturatingUsageSum(values ...int64) int64 {
	var total int64
	for _, value := range values {
		if value <= 0 {
			continue
		}
		if value > math.MaxInt64-total {
			return math.MaxInt64
		}
		total += value
	}
	return total
}
func (i *responseInspector) TerminalError() error {
	if i.terminalFailure {
		return errUpstreamStreamFailed
	}
	if !i.terminalSuccess {
		return errUpstreamStreamIncomplete
	}
	return nil
}
func (i *responseInspector) observeTerminal(data []byte) {
	if bytes.Equal(data, []byte("[DONE]")) {
		if i.protocol == streamProtocolChat {
			i.terminalSuccess = true
		}
		return
	}
	var payload struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return
	}
	switch i.protocol {
	case streamProtocolResponses:
		switch payload.Type {
		case "response.completed":
			i.terminalSuccess = true
		case "response.failed", "response.incomplete", "response.error", "error":
			i.markTerminalFailure(data)
		}
	case streamProtocolChat:
		if payload.Type == "error" {
			i.markTerminalFailure(data)
		}
	case streamProtocolAnthropic:
		switch payload.Type {
		case "message_stop":
			i.terminalSuccess = true
		case "error":
			i.markTerminalFailure(data)
		}
	case streamProtocolImage:
		switch payload.Type {
		case "image_generation.completed":
			i.terminalSuccess = true
		case "image_generation.failed", "error":
			i.markTerminalFailure(data)
		}
	}
}
func (i *responseInspector) markTerminalFailure(data []byte) {
	i.terminalFailure = true
	if i.metadata.StreamFailure != nil {
		return
	}
	diagnostic := projectStreamFailureDiagnostic(data)
	if len(diagnostic.Body) > 0 {
		i.metadata.StreamFailure = &diagnostic
	}
}
func projectStreamFailureDiagnostic(data []byte) gateway.StreamFailureDiagnostic {
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil {
		return gateway.StreamFailureDiagnostic{}
	}
	projected := make(map[string]json.RawMessage)
	copySafeDiagnosticFields(projected, root, "type", "status", "code", "message", "param")
	if raw := projectSafeErrorValue(root["error"]); len(raw) > 0 {
		projected["error"] = raw
	}
	if responseRaw := root["response"]; len(responseRaw) > 0 {
		var response map[string]json.RawMessage
		if json.Unmarshal(responseRaw, &response) == nil {
			safeResponse := make(map[string]json.RawMessage)
			copySafeDiagnosticFields(safeResponse, response, "id", "status", "code", "message")
			if raw := projectSafeErrorValue(response["error"]); len(raw) > 0 {
				safeResponse["error"] = raw
			}
			if raw := projectSafeErrorValue(response["incomplete_details"]); len(raw) > 0 {
				safeResponse["incomplete_details"] = raw
			}
			if len(safeResponse) > 0 {
				if encoded, err := json.Marshal(safeResponse); err == nil {
					projected["response"] = encoded
				}
			}
		}
	}
	if len(projected) == 0 {
		return gateway.StreamFailureDiagnostic{}
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return gateway.StreamFailureDiagnostic{}
	}
	diagnostic := gateway.StreamFailureDiagnostic{Body: encoded}
	if len(diagnostic.Body) > maxStreamFailureDiagnosticBytes {
		bounded := diagnostic.Body[:maxStreamFailureDiagnosticBytes]
		for len(bounded) > 0 && !utf8.Valid(bounded) {
			bounded = bounded[:len(bounded)-1]
		}
		diagnostic.Body = append([]byte(nil), bounded...)
		diagnostic.BodyTruncated = true
	} else {
		diagnostic.Body = append([]byte(nil), diagnostic.Body...)
	}
	return diagnostic
}
func copySafeDiagnosticFields(destination, source map[string]json.RawMessage, fields ...string) {
	for _, field := range fields {
		if raw := projectSafeScalar(source[field]); len(raw) > 0 {
			destination[field] = raw
		}
	}
}
func projectSafeErrorValue(raw json.RawMessage) json.RawMessage {
	if scalar := projectSafeScalar(raw); len(scalar) > 0 {
		return scalar
	}
	var value map[string]json.RawMessage
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	projected := make(map[string]json.RawMessage)
	copySafeDiagnosticFields(projected, value, "type", "status", "code", "message", "param", "reason")
	if len(projected) == 0 {
		return nil
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return nil
	}
	return encoded
}
func projectSafeScalar(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	switch value.(type) {
	case nil, string, bool, float64:
		return append(json.RawMessage(nil), raw...)
	default:
		return nil
	}
}
func (i *responseInspector) Finish() {
	if len(i.pending) == 0 {
		return
	}
	i.pending = append(i.pending, '\n')
	i.Inspect(nil)
}
func extractMetadata(data []byte) responseMetadata {
	var root responsePayloadDTO
	if json.Unmarshal(data, &root) != nil {
		return responseMetadata{}
	}
	metadata := responseMetadata{ResponseID: root.ID, Model: root.Model, SequenceNumber: root.SequenceNumber}
	usage := root.Usage
	if root.Response != nil {
		if metadata.ResponseID == "" {
			metadata.ResponseID = root.Response.ID
		}
		if metadata.Model == "" {
			metadata.Model = root.Response.Model
		}
		if metadata.SequenceNumber == 0 {
			metadata.SequenceNumber = root.Response.SequenceNumber
		}
		if usage == nil {
			usage = root.Response.Usage
		}
	}
	if usage == nil {
		return metadata
	}
	metadata.Usage = usage.toGatewayUsage(metadata.Model)
	metadata.cacheCreationInputTokens = usage.CacheCreationInputTokens
	return metadata
}
