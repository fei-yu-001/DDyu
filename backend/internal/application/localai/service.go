package localai

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Service 把本机 grok CLI 以 headless 模式包装成可被创意工坊调用的对话服务。
// 与账号池完全隔离：子进程直接跑在部署机上，不经过 provider / egress / 审计。
type Service struct {
	bin             string
	workDir         string
	timeout         time.Duration
	disallowedTools string
	sem             chan struct{}
	logger          *slog.Logger
}

type Config struct {
	Bin             string
	WorkDir         string
	Timeout         time.Duration
	MaxConcurrent   int
	DisallowedTools string
}

// maxPromptChars 低于 Windows CreateProcess 32767 字符命令行上限，留出参数名与转义余量。
const maxPromptChars = 28000

func New(config Config, logger *slog.Logger) (*Service, error) {
	workDir := strings.TrimSpace(config.WorkDir)
	if workDir == "" {
		return nil, errors.New("localai: workDir 不能为空")
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, fmt.Errorf("localai: 创建工作目录 %s: %w", workDir, err)
	}
	// CLI 的 --cwd 以它自己的方式解析相对路径，直接传绝对路径最稳。
	absWorkDir, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("localai: 解析工作目录 %s: %w", workDir, err)
	}
	maxConcurrent := config.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = 2
	}
	timeout := config.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	return &Service{
		bin:             strings.TrimSpace(config.Bin),
		workDir:         absWorkDir,
		timeout:         timeout,
		disallowedTools: strings.TrimSpace(config.DisallowedTools),
		sem:             make(chan struct{}, maxConcurrent),
		logger:          logger,
	}, nil
}

type Model struct {
	ID       string `json:"id"`
	Default  bool   `json:"-"`
	Note     string `json:"-"`
	Disabled bool   `json:"-"`
}

// ListModels 解析 `grok models` 输出，返回本机 CLI 可用的模型目录。
// CLI 未登录时目录仍然有效（内置默认），聊天时才报认证错误。
func (s *Service) ListModels(ctx context.Context) ([]Model, error) {
	stdout, stderr, err := s.run(ctx, "models")
	if err != nil {
		return nil, fmt.Errorf("localai: 读取模型目录: %s", firstLine(stderr, stdout, err.Error()))
	}
	models := parseModels(stdout)
	if len(models) == 0 {
		return nil, errors.New("localai: 模型目录为空，请确认 grok CLI 已正确安装")
	}
	return models, nil
}

func parseModels(output string) []Model {
	var models []Model
	inList := false
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Available models:") {
			inList = true
			continue
		}
		if !inList {
			continue
		}
		if trimmed == "" {
			continue
		}
		var name string
		switch {
		case strings.HasPrefix(trimmed, "* "):
			name = strings.TrimPrefix(trimmed, "* ")
		case strings.HasPrefix(trimmed, "- "):
			name = strings.TrimPrefix(trimmed, "- ")
		default:
			continue
		}
		model := Model{}
		if rest, ok := strings.CutPrefix(name, "(default)"); ok {
			// 形如 "* (default) grok-4.6" 的兜底顺序。
			name = strings.TrimSpace(rest)
		}
		if idx := strings.Index(name, "("); idx >= 0 {
			note := strings.TrimSpace(name[idx:])
			name = strings.TrimSpace(name[:idx])
			if strings.Contains(note, "default") {
				model.Default = true
			}
			model.Note = strings.Trim(note, "()")
		}
		if name == "" {
			continue
		}
		model.ID = name
		if model.Note == "unauthenticated" {
			model.Disabled = true
		}
		models = append(models, model)
	}
	return models
}

type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type StreamEvent struct {
	Type string // "text" | "thought"
	Data string
}

// StreamChat 以 headless 模式运行一次 grok CLI 并把 streaming-json 事件转发给 emit。
// emit 在单一线程内被顺序调用；返回时子进程已结束并回收。
func (s *Service) StreamChat(ctx context.Context, model string, messages []ChatMessage, emit func(StreamEvent)) error {
	prompt := buildPrompt(messages)
	if prompt == "" {
		return errors.New("localai: 对话内容为空")
	}
	if len([]rune(prompt)) > maxPromptChars {
		return fmt.Errorf("localai: 对话过长（%d 字符，上限 %d），请开新会话", len([]rune(prompt)), maxPromptChars)
	}
	if strings.TrimSpace(model) == "" {
		model = "grok-4.6"
	}

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	runCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	args := []string{
		"-p", prompt,
		"-m", model,
		"--cwd", s.workDir,
		"--output-format", "streaming-json",
		"--always-approve",
	}
	if s.disallowedTools != "" {
		args = append(args, "--disallowed-tools", s.disallowedTools)
	}

	cmd := exec.CommandContext(runCtx, s.bin, args...)
	cmd.Dir = s.workDir
	hideConsole(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("localai: 建立输出管道: %w", err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("localai: 启动 %s: %w", s.bin, err)
	}

	waitErr := s.pump(stdout, emit)
	// pump 读到 EOF 后进程可能仍在收尾；Wait 回收资源并拿 exit code。
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	waitTimeout := time.NewTimer(30 * time.Second)
	defer waitTimeout.Stop()
	select {
	case err := <-waitDone:
		waitErr = errors.Join(waitErr, err)
	case <-waitTimeout.C:
		_ = cmd.Process.Kill()
		waitErr = errors.Join(waitErr, <-waitDone)
	}

	if runCtx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("localai: 本机请求超时（%s）", s.timeout)
	}
	var exitErr *exec.ExitError
	if waitErr != nil && errors.As(waitErr, &exitErr) {
		return fmt.Errorf("localai: CLI 退出码 %d: %s", exitErr.ExitCode(), firstLine(stderr.String(), ""))
	}
	return waitErr
}

// pump 逐行解析 streaming-json 并转发，直到 EOF。非 JSON 行（CLI 告警/认证提示）忽略，
// 但 exit code 非 0 时由调用方把 stderr 呈现给用户。
func (s *Service) pump(stdout io.Reader, emit func(StreamEvent)) error {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var event struct {
			Type       string `json:"type"`
			Data       string `json:"data"`
			StopReason string `json:"stopReason"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		switch event.Type {
		case "text", "thought":
			if event.Data != "" {
				emit(StreamEvent{Type: event.Type, Data: event.Data})
			}
		case "end":
			return nil
		default:
			// tool 等其余事件在聊天通道中被 denylist 拦截，出现时忽略。
		}
	}
	return scanner.Err()
}

// buildPrompt 按官方 headless 约定拼接：单条消息直传正文，多条以 "role: content" 逐行组成。
func buildPrompt(messages []ChatMessage) string {
	var usable []ChatMessage
	for _, message := range messages {
		content := strings.TrimSpace(message.Content)
		if content == "" {
			continue
		}
		role := strings.TrimSpace(message.Role)
		if role == "" {
			role = "user"
		}
		usable = append(usable, ChatMessage{Role: role, Content: content})
	}
	if len(usable) == 0 {
		return ""
	}
	if len(usable) == 1 {
		return usable[0].Content
	}
	var builder strings.Builder
	for i, message := range usable {
		if i > 0 {
			builder.WriteString("\n\n")
		}
		builder.WriteString(message.Role)
		builder.WriteString(": ")
		builder.WriteString(message.Content)
	}
	return builder.String()
}

func (s *Service) run(ctx context.Context, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, s.bin, args...)
	cmd.Dir = s.workDir
	hideConsole(cmd)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func firstLine(values ...string) string {
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if line, _, found := strings.Cut(trimmed, "\n"); found {
			trimmed = strings.TrimSpace(line)
		}
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// EnsureWorkDir 在装配期再次确认工作目录存在（配置热更路径复用同一目录时使用）。
func (s *Service) EnsureWorkDir() error {
	return os.MkdirAll(s.workDir, 0o755)
}

func (s *Service) WorkDirName() string { return filepath.Base(s.workDir) }
