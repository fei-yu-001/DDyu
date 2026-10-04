package localai

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&strings.Builder{}, nil))
}

func TestParseModels(t *testing.T) {
	output := "Default model: grok-4.6\n\nAvailable models:\n  * grok-4.6 (default)\n  - grok-4.5\n  * grok-code (unauthenticated)\n"
	models := parseModels(output)
	if len(models) != 3 {
		t.Fatalf("expected 3 models, got %d: %+v", len(models), models)
	}
	if models[0].ID != "grok-4.6" || !models[0].Default {
		t.Fatalf("first model should be grok-4.6 (default), got %+v", models[0])
	}
	if models[1].ID != "grok-4.5" || models[1].Default {
		t.Fatalf("second model should be grok-4.5 without default, got %+v", models[1])
	}
	if models[2].ID != "grok-code" || !models[2].Disabled {
		t.Fatalf("third model should be grok-code disabled, got %+v", models[2])
	}
}

func TestParseModelsIgnoresPreamble(t *testing.T) {
	output := "You are not authenticated.\n\nDefault model: grok-4.6\n\nAvailable models:\n  * grok-4.6\n"
	models := parseModels(output)
	if len(models) != 1 || models[0].ID != "grok-4.6" {
		t.Fatalf("expected only the listed model, got %+v", models)
	}
}

func TestBuildPrompt(t *testing.T) {
	if got := buildPrompt([]ChatMessage{{Role: "user", Content: "hi"}}); got != "hi" {
		t.Fatalf("single message should pass through, got %q", got)
	}
	got := buildPrompt([]ChatMessage{
		{Role: "system", Content: "be brief"},
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi there"},
		{Role: "user", Content: "how are you"},
	})
	want := "system: be brief\n\nuser: hello\n\nassistant: hi there\n\nuser: how are you"
	if got != want {
		t.Fatalf("multi-message prompt mismatch:\n got %q\nwant %q", got, want)
	}
	if buildPrompt([]ChatMessage{{Role: "user", Content: "   "}}) != "" {
		t.Fatal("blank-only messages should produce an empty prompt")
	}
}

func TestStreamChatRejectsLongPrompt(t *testing.T) {
	service, err := New(Config{Bin: "grok-nonexistent", WorkDir: t.TempDir(), Timeout: time.Second, MaxConcurrent: 1}, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	long := strings.Repeat("字", maxPromptChars+1)
	err = service.StreamChat(context.Background(), "grok-4.6", []ChatMessage{{Role: "user", Content: long}}, func(StreamEvent) {})
	if err == nil || !strings.Contains(err.Error(), "对话过长") {
		t.Fatalf("expected prompt length error, got %v", err)
	}
}

func TestStreamChatStartsProcess(t *testing.T) {
	// bin 不存在时应立即失败而不是挂起，证明参数构造路径无误。
	service, err := New(Config{Bin: "grok-nonexistent-for-test", WorkDir: t.TempDir(), Timeout: 3 * time.Second, MaxConcurrent: 1}, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = service.StreamChat(context.Background(), "grok-4.6", []ChatMessage{{Role: "user", Content: "hi"}}, func(StreamEvent) {})
	if err == nil {
		t.Fatal("expected error for missing binary")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("should fail fast on missing binary, got %v", err)
	}
}

func TestEmptyMessagesRejected(t *testing.T) {
	service, err := New(Config{Bin: "grok", WorkDir: t.TempDir(), Timeout: time.Second, MaxConcurrent: 1}, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = service.StreamChat(context.Background(), "grok-4.6", nil, func(StreamEvent) {})
	if err == nil || !strings.Contains(err.Error(), "对话内容为空") {
		t.Fatalf("expected empty content error, got %v", err)
	}
}
