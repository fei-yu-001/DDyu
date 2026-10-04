// Package localai 把本机 grok CLI 通道暴露为 OpenAI 兼容端点（创意工坊「本地 AI」）。
// 通道与账号池完全隔离：不占推理并发闸，不走 egress / 审计 / 质量守护；
// 鉴权沿用客户端密钥（middleware.ClientAuth），与 /v1 其余端点同一把钥匙。
package localai

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	localaiapp "github.com/chenyme/grok2api/backend/internal/application/localai"
	"github.com/gin-gonic/gin"
)

type Handler struct {
	service *localaiapp.Service
}

func NewHandler(service *localaiapp.Service) *Handler {
	return &Handler{service: service}
}

func (h *Handler) Register(router *gin.RouterGroup) {
	router.GET("/models", h.listModels)
	router.POST("/chat/completions", h.chatCompletions)
}

func (h *Handler) listModels(c *gin.Context) {
	models, err := h.service.ListModels(c.Request.Context())
	if err != nil {
		writeOpenAIError(c, http.StatusServiceUnavailable, "local_ai_unavailable", err.Error())
		return
	}
	items := make([]gin.H, 0, len(models))
	for _, model := range models {
		items = append(items, gin.H{"id": model.ID, "object": "model", "owned_by": "local-ai"})
	}
	c.JSON(http.StatusOK, gin.H{"object": "list", "data": items})
}

type chatMessageRequest struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string               `json:"model"`
	Stream   bool                 `json:"stream"`
	Messages []chatMessageRequest `json:"messages"`
}

func (h *Handler) chatCompletions(c *gin.Context) {
	var request chatRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		writeOpenAIError(c, http.StatusBadRequest, "invalid_request", "请求参数无效: "+err.Error())
		return
	}
	messages := make([]localaiapp.ChatMessage, 0, len(request.Messages))
	for _, message := range request.Messages {
		messages = append(messages, localaiapp.ChatMessage{Role: message.Role, Content: message.Content})
	}
	// 创意工坊以 "local:" 前缀标识本地模型；剥掉后传给 CLI。
	model := strings.TrimPrefix(strings.TrimSpace(request.Model), "local:")

	if !request.Stream {
		h.completeOnce(c, model, messages)
		return
	}
	h.streamChunks(c, model, messages)
}

func (h *Handler) completeOnce(c *gin.Context, model string, messages []localaiapp.ChatMessage) {
	var text, reasoning strings.Builder
	err := h.service.StreamChat(c.Request.Context(), model, messages, func(event localaiapp.StreamEvent) {
		if event.Type == "text" {
			text.WriteString(event.Data)
			return
		}
		if event.Type == "thought" {
			reasoning.WriteString(event.Data)
		}
	})
	if err != nil {
		writeOpenAIError(c, http.StatusBadGateway, "local_ai_failed", err.Error())
		return
	}
	message := gin.H{"role": "assistant", "content": text.String()}
	if reasoning.Len() > 0 {
		message["reasoning_content"] = reasoning.String()
	}
	c.JSON(http.StatusOK, gin.H{
		"id":      newCompletionID(),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []gin.H{{
			"index":         0,
			"message":       message,
			"finish_reason": "stop",
		}},
	})
}

func (h *Handler) streamChunks(c *gin.Context, model string, messages []localaiapp.ChatMessage) {
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		writeOpenAIError(c, http.StatusInternalServerError, "stream_unsupported", "当前连接不支持流式响应")
		return
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	id := newCompletionID()
	created := time.Now().Unix()
	// ctx 直接绑请求：客户端断开时 CommandContext 会杀掉 grok 子进程。
	ctx := c.Request.Context()
	writeChunk := func(delta gin.H) bool {
		return writeSSE(c, gin.H{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []gin.H{{"index": 0, "delta": delta, "finish_reason": nil}},
		})
	}

	first := true
	err := h.service.StreamChat(ctx, model, messages, func(event localaiapp.StreamEvent) {
		if ctx.Err() != nil {
			return
		}
		if first {
			first = false
			if !writeChunk(gin.H{"role": "assistant"}) {
				return
			}
		}
		switch event.Type {
		case "text":
			_ = writeChunk(gin.H{"content": event.Data})
		case "thought":
			_ = writeChunk(gin.H{"reasoning_content": event.Data})
		}
	})
	if err != nil && ctx.Err() == nil {
		// 流已经开始（200 已写出），只能按 OpenAI 惯例补一条错误事件再收尾。
		writeSSE(c, gin.H{"error": gin.H{"message": err.Error(), "type": "server_error", "code": "local_ai_failed", "param": nil}})
	}
	if !first {
		writeSSE(c, gin.H{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []gin.H{{"index": 0, "delta": gin.H{}, "finish_reason": "stop"}},
		})
		_, _ = c.Writer.WriteString("data: [DONE]\n\n")
		flusher.Flush()
	}
}

// writeSSE 以 "data: <json>\n" 形式写一条 SSE 事件并立即冲刷。
func writeSSE(c *gin.Context, payload gin.H) bool {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	if _, err = c.Writer.Write(append(append([]byte("data: "), encoded...), '\n')); err != nil {
		return false
	}
	if flusher, ok := c.Writer.(http.Flusher); ok {
		flusher.Flush()
	}
	return true
}

func newCompletionID() string {
	return "chatcmpl-local-" + time.Now().UTC().Format("20060102150405.000000000")
}

func writeOpenAIError(c *gin.Context, status int, code, message string) {
	errorType := "invalid_request_error"
	switch {
	case status == http.StatusUnauthorized:
		errorType = "authentication_error"
	case status == http.StatusTooManyRequests:
		errorType = "rate_limit_error"
	case status >= 500:
		errorType = "server_error"
	}
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"message": message, "type": errorType, "code": code, "param": nil}})
}
