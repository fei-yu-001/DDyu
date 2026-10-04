// Package accountfactory 把 grok-bytao 注册机（tools/grok-bytao）桥接进管理端：
// 一键拉起注册进程、回传运行状态与日志，并在注册结束后把账本里号池没有的
// 账号行导入 grok_web 池。与注册机只通过「子进程 CLI + 账本文本」交互，
// 不 import 其代码，两边保持独立演进。
package accountfactory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	accountapp "github.com/chenyme/grok2api/backend/internal/application/account"
	accountsyncapp "github.com/chenyme/grok2api/backend/internal/application/accountsync"
	"github.com/chenyme/grok2api/backend/internal/shared/response"
	"github.com/gin-gonic/gin"
)

const (
	maxRegisterCount     = 50
	maxLedgerAccounts    = 10000
	logTailBytes         = 8 << 10
	processKillGraceNote = "注册进程以进程组整体终止，注册机拉起的浏览器子进程一并结束"
)

// Handler 持有账号服务用于导入；注册进程状态只存在内存里，重启即清零。
type Handler struct {
	service *accountapp.Service
	sync    accountSynchronizer

	mu         sync.Mutex
	running    bool
	cmd        *exec.Cmd
	cancelKill func()
	startedAt  time.Time
	finishedAt time.Time
	exitCode   int
	exitErr    error
	logBuf     bytes.Buffer
}

// accountSynchronizer 与 account 包的约束一致：导入完成后对新增账号做初始同步，
// 以同步成败作为"账号可用"的判定依据。
type accountSynchronizer interface {
	SyncStreamObserved(ctx context.Context, accountIDs <-chan uint64, observer func(completed, total int)) accountsyncapp.Result
}

func NewHandler(service *accountapp.Service, sync accountSynchronizer) *Handler {
	// exitCode 初始 -1：0 是合法退出码，零值会被前端误读为"上次正常退出"。
	return &Handler{service: service, sync: sync, exitCode: -1}
}

func (h *Handler) Register(router *gin.RouterGroup) {
	router.GET("/account-factory/status", h.status)
	router.POST("/account-factory/register", h.register)
	router.POST("/account-factory/stop", h.stop)
	router.POST("/account-factory/import-ledger", h.importLedger)
}

// ledgerPath 与 scripts/import_bytao_to_ddyu.py 的默认值保持一致；
// GROK_BYTAO_LEDGER 可整体改指向其他账本。
func ledgerPath() string {
	if value := strings.TrimSpace(os.Getenv("GROK_BYTAO_LEDGER")); value != "" {
		return value
	}
	return filepath.Join("tools", "grok-bytao", "data", "accounts_cli.txt")
}

// moduleDir 是注册机模块根（register_cli.py 所在目录）；账本在 data/ 子目录，
// 不能从账本路径推导。GROK_BYTAO_MODULE_DIR 可覆盖。
func moduleDir() string {
	if value := strings.TrimSpace(os.Getenv("GROK_BYTAO_MODULE_DIR")); value != "" {
		return value
	}
	return filepath.Join("tools", "grok-bytao")
}

type registerRequest struct {
	Count int `json:"count"`
}

func (h *Handler) register(c *gin.Context) {
	var request registerRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.Count < 0 {
		response.Error(c, http.StatusBadRequest, "invalidFactoryRequest", "注册数量无效")
		return
	}
	if request.Count == 0 {
		request.Count = 1
	}
	if request.Count > maxRegisterCount {
		response.Error(c, http.StatusBadRequest, "invalidFactoryRequest", fmt.Sprintf("单次最多注册 %d 个账号", maxRegisterCount))
		return
	}

	h.mu.Lock()
	if h.running {
		h.mu.Unlock()
		response.Error(c, http.StatusConflict, "accountFactoryBusy", "注册机已在运行，请先等待完成或停止当前任务")
		return
	}
	script := filepath.Join(moduleDir(), "register_cli.py")
	if _, err := os.Stat(script); err != nil {
		h.mu.Unlock()
		response.Error(c, http.StatusNotFound, "accountFactoryMissing", "未找到注册机脚本 tools/grok-bytao/register_cli.py")
		return
	}
	interpreter, err := lookupPython()
	if err != nil {
		h.mu.Unlock()
		response.Error(c, http.StatusInternalServerError, "accountFactoryNoPython", "未找到可用的 Python 解释器，请安装 Python 3.12+ 并加入 PATH")
		return
	}
	cmd := exec.Command(interpreter, "-u", "register_cli.py", "--extra", strconv.Itoa(request.Count), "--threads", "1")
	cmd.Dir = moduleDir()
	logWriter := &lockedTail{buf: &h.logBuf, limit: logTailBytes}
	cmd.Stdout = logWriter
	cmd.Stderr = logWriter
	if runtime.GOOS != "windows" {
		cmd.SysProcAttr = sysProcAttrForGroup()
	}
	if err := cmd.Start(); err != nil {
		h.mu.Unlock()
		response.Error(c, http.StatusInternalServerError, "accountFactoryStartFailed", "注册机启动失败: "+err.Error())
		return
	}
	h.running = true
	h.cmd = cmd
	h.cancelKill = newProcessKiller(cmd)
	h.startedAt = time.Now()
	h.finishedAt = time.Time{}
	h.exitCode = -1
	h.exitErr = nil
	h.logBuf.Reset()
	pid := cmd.Process.Pid
	h.mu.Unlock()

	go func() {
		waitErr := cmd.Wait()
		h.mu.Lock()
		h.running = false
		h.finishedAt = time.Now()
		h.exitCode = cmd.ProcessState.ExitCode()
		h.exitErr = waitErr
		h.mu.Unlock()
		// 正常结束即自动对账导入，页面是否开着都能把新账号入库；
		// 导入结果写入 logTail 供用户查看。前端轮询到退出后也会导入一次，
		// 两边都按邮箱对账幂等，重复触发只多一次空查。
		if cmd.ProcessState.ExitCode() == 0 && h.sync != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			defer cancel()
			if _, err := h.runLedgerImport(ctx); err != nil {
				h.mu.Lock()
				fmt.Fprintf(&h.logBuf, "\n[ddyu] 自动导入失败: %v\n", err)
				h.mu.Unlock()
			}
		}
	}()
	response.Success(c, http.StatusOK, gin.H{"started": true, "pid": pid, "count": request.Count})
}

func (h *Handler) stop(c *gin.Context) {
	h.mu.Lock()
	if !h.running || h.cmd == nil || h.cmd.Process == nil {
		h.mu.Unlock()
		response.Error(c, http.StatusConflict, "accountFactoryNotRunning", "注册机当前未在运行")
		return
	}
	killer := h.cancelKill
	h.mu.Unlock()
	if killer != nil {
		killer()
	}
	response.Success(c, http.StatusOK, gin.H{"stopped": true, "note": processKillGraceNote})
}

type factoryStatus struct {
	Running    bool      `json:"running"`
	StartedAt  time.Time `json:"startedAt,omitempty"`
	FinishedAt time.Time `json:"finishedAt,omitempty"`
	ExitCode   int       `json:"exitCode"`
	ExitError  string    `json:"exitError,omitempty"`
	LogTail    string    `json:"logTail"`
	LedgerPath string    `json:"ledgerPath"`
	LedgerRows int       `json:"ledgerRows"`
}

func (h *Handler) status(c *gin.Context) {
	h.mu.Lock()
	value := factoryStatus{
		Running:    h.running,
		StartedAt:  h.startedAt,
		FinishedAt: h.finishedAt,
		ExitCode:   h.exitCode,
		LogTail:    h.logBuf.String(),
		LedgerPath: ledgerPath(),
	}
	if h.exitErr != nil {
		value.ExitError = h.exitErr.Error()
	}
	h.mu.Unlock()
	value.LedgerRows = countLedgerRows(value.LedgerPath)
	response.Success(c, http.StatusOK, value)
}

// importLedger 读取账本，与号池已注册的邮箱对账，只把缺失的账号行导入 grok_web 池；
// 已存在的账号不会被重复创建或触碰。导入后由同步管线自动验证可用性，
// 初始同步失败的账号会被标记为失效且不参与调度。
func (h *Handler) importLedger(c *gin.Context) {
	summary, err := h.runLedgerImport(c.Request.Context())
	if err != nil {
		status := http.StatusBadRequest
		code := "accountFactoryImportFailed"
		var ledgerErr *ledgerImportError
		if errors.As(err, &ledgerErr) {
			status, code = ledgerErr.status, ledgerErr.code
		}
		response.Error(c, status, code, err.Error())
		return
	}
	response.Success(c, http.StatusOK, summary)
}

// ledgerImportError 带预置 HTTP 状态与错误码，供 HTTP 层与后台自动导入共用。
type ledgerImportError struct {
	status int
	code   string
	err    error
}

func (e *ledgerImportError) Error() string { return e.err.Error() }
func (e *ledgerImportError) Unwrap() error { return e.err }

func ledgerFail(status int, code, message string) *ledgerImportError {
	return &ledgerImportError{status: status, code: code, err: errors.New(message)}
}

// runLedgerImport 是对账导入的共用实现：HTTP 接口与注册进程正常结束后的
// 自动入库都走这里，按邮箱对账幂等。
func (h *Handler) runLedgerImport(ctx context.Context) (gin.H, error) {
	path := ledgerPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, ledgerFail(http.StatusNotFound, "accountFactoryLedgerMissing", "未找到注册机账本 "+path)
	}
	entries, invalidLines := parseLedger(string(raw))
	if len(entries) == 0 {
		return nil, ledgerFail(http.StatusBadRequest, "accountFactoryLedgerEmpty", "账本中没有可识别的账号行（email----password----sso）")
	}
	// 响应同时带账本解析统计与导入计数，前端据此展示"账本 X 行 / 新导入 Y"。
	summary := gin.H{"parsedRows": len(entries), "invalidRows": len(invalidLines)}

	existing, err := h.poolEmails(ctx)
	if err != nil {
		return nil, ledgerFail(http.StatusInternalServerError, "accountFactoryImportFailed", "读取号池失败: "+err.Error())
	}
	fresh := make([]map[string]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if _, ok := existing[strings.ToLower(entry.email)]; ok {
			continue
		}
		tokenKey := entry.token
		if _, ok := seen[tokenKey]; ok {
			continue
		}
		seen[tokenKey] = struct{}{}
		fresh = append(fresh, map[string]string{"name": entry.email, "email": entry.email, "sso_token": entry.token})
	}
	if len(fresh) == 0 {
		summary["missingRows"] = 0
		return summary, nil
	}

	document, err := json.Marshal(map[string]any{"provider": "grok_web", "accounts": fresh})
	if err != nil {
		return nil, ledgerFail(http.StatusInternalServerError, "accountFactoryImportFailed", err.Error())
	}
	result, err := h.service.ImportWebCredentialDocumentsWithProgress(ctx, [][]byte{document}, nil, nil)
	if err != nil {
		return nil, ledgerFail(http.StatusBadRequest, "accountFactoryImportFailed", "导入账本账号失败: "+err.Error())
	}
	// 新账号逐一做初始同步（额度/状态拉取），同步成功即视为"可用账号入库"。
	synced, syncFailed := 0, 0
	if len(result.AccountIDs) > 0 && h.sync != nil {
		ids := make(chan uint64, len(result.AccountIDs))
		for _, id := range result.AccountIDs {
			ids <- id
		}
		close(ids)
		syncResult := h.sync.SyncStreamObserved(ctx, ids, nil)
		synced, syncFailed = syncResult.Succeeded, syncResult.Failed
	}
	summary["missingRows"] = len(fresh)
	summary["created"] = result.Created
	summary["updated"] = result.Updated
	summary["skipped"] = result.Skipped
	summary["failed"] = result.Failed
	summary["synced"] = synced
	summary["syncFailed"] = syncFailed
	return summary, nil
}

type ledgerEntry struct {
	email string
	token string
}

func parseLedger(text string) ([]ledgerEntry, []int) {
	entries := make([]ledgerEntry, 0, 128)
	invalid := make([]int, 0)
	for index, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "----")
		if len(parts) < 3 {
			invalid = append(invalid, index+1)
			continue
		}
		email := strings.TrimSpace(parts[0])
		token := strings.TrimSpace(parts[len(parts)-1])
		if email == "" || token == "" || len(token) < 20 || strings.ContainsAny(token, " \t") {
			invalid = append(invalid, index+1)
			continue
		}
		if len(entries) >= maxLedgerAccounts {
			break
		}
		entries = append(entries, ledgerEntry{email: email, token: token})
	}
	return entries, invalid
}

func (h *Handler) poolEmails(ctx context.Context) (map[string]struct{}, error) {
	emails := make(map[string]struct{}, 256)
	const pageSize = 100
	for page := 1; page <= 500; page++ {
		views, total, err := h.service.List(ctx, page, pageSize, "", accountapp.ListFilter{Provider: "grok_web"})
		if err != nil {
			return nil, err
		}
		for _, view := range views {
			if email := strings.ToLower(strings.TrimSpace(view.Credential.Email)); email != "" {
				emails[email] = struct{}{}
			}
		}
		if int64(page*pageSize) >= total || len(views) == 0 {
			break
		}
	}
	return emails, nil
}

func countLedgerRows(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	rows := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) != "" {
			rows++
		}
	}
	return rows
}

// lookupPython 依次探测 python / python3 / py，兼容 Windows 与 Linux 环境。
func lookupPython() (string, error) {
	for _, name := range []string{"python", "python3", "py"} {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", errors.New("python not found")
}

// lockedTail 让子进程 stdout/stderr 并发写入时保持环形上限内的完整行。
type lockedTail struct {
	buf   *bytes.Buffer
	limit int
	mu    sync.Mutex
}

func (t *lockedTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if t.buf.Len() > t.limit {
		kept := t.buf.Bytes()[t.buf.Len()-t.limit:]
		if index := bytes.IndexByte(kept, '\n'); index >= 0 {
			kept = kept[index+1:]
		}
		t.buf.Reset()
		t.buf.Write(kept)
	}
	return len(p), nil
}

var _ io.Writer = (*lockedTail)(nil)
