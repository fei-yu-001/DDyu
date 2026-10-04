// Package iq exposes the administrator surface of the IQ gate: the verdict
// table, its counters, a bounded sweep trigger, a per-account re-probe, and the
// manual exemption toggle.
package iq

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	egressapp "github.com/chenyme/grok2api/backend/internal/application/egress"
	iqapp "github.com/chenyme/grok2api/backend/internal/application/iq"
	"github.com/chenyme/grok2api/backend/internal/repository"
	"github.com/chenyme/grok2api/backend/internal/shared/response"
	"github.com/gin-gonic/gin"
)

const (
	// maxSweepPageSize bounds the sweep trigger. A sweep is N real model calls
	// (up to 3 per account, 80-200s each), so an unbounded trigger from a
	// browser would be a trivial way to burn the upstream for hours.
	maxSweepAccounts = 200
	// maxManualProbesPerRequest bounds the batch manual re-probe for the same
	// reason.
	maxManualProbes = 20
	// maxProbeWait bounds how long an HTTP-triggered probe may run. The model
	// can think silently for over two minutes, so this has to clear that, but
	// it must not let a request thread pin a connection open indefinitely.
	maxProbeWait = 8 * time.Minute
)

type Handler struct {
	service *iqapp.Service
}

func NewHandler(service *iqapp.Service) *Handler { return &Handler{service: service} }

// contextWithTimeout bounds a probe-triggering request. The model can think
// silently for over two minutes on the IQ question, so the budget must clear
// the gateway's first-output grace, but a request thread must not stay pinned
// to a connection indefinitely.
func contextWithTimeout(c *gin.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.Request.Context(), timeout)
}

func (h *Handler) Register(router *gin.RouterGroup) {
	router.GET("/account-iq", h.list)
	router.GET("/account-iq/summary", h.summary)
	router.POST("/account-iq/sweep", h.sweep)
	router.POST("/account-iq/probe", h.probeMany)
	router.POST("/account-iq/:id/probe", h.probeOne)
	router.PUT("/account-iq/:id/exempt", h.setExempt)
}

type probeResponse struct {
	AccountID     uint64    `json:"accountId"`
	Name          string    `json:"name"`
	Email         string    `json:"email"`
	Verdict       string    `json:"verdict"`
	Score         float64   `json:"score"`
	Attempts      int       `json:"attempts"`
	Model         string    `json:"model"`
	AnswerTail    string    `json:"answerTail"`
	CheckedAt     time.Time `json:"checkedAt"`
	NextCheckAt   time.Time `json:"nextCheckAt"`
	Exempt        bool      `json:"exempt"`
	Blocking      bool      `json:"blocking"`
	Enabled       bool      `json:"enabled"`
	AuthStatus    string    `json:"authStatus"`
	LastRequestID string    `json:"lastRequestId"`
}

func newProbeResponse(view repository.IQProbeView) probeResponse {
	probe := view.Probe
	return probeResponse{
		AccountID: view.AccountID, Name: view.Name, Email: view.Email,
		Verdict: string(probe.Verdict), Score: probe.Score, Attempts: probe.Attempts,
		Model: probe.Model, AnswerTail: probe.AnswerTail, CheckedAt: probe.CheckedAt,
		NextCheckAt: probe.NextCheckAt, Exempt: probe.Exempt, Blocking: view.Blocking,
		Enabled: view.Enabled, AuthStatus: view.AuthStatus, LastRequestID: probe.LastRequestID,
	}
}

func (h *Handler) list(c *gin.Context) {
	page, pageSize := pagination(c)
	filter := repository.IQProbeListFilter{Verdict: c.Query("verdict"), Search: c.Query("search")}
	if raw := strings.TrimSpace(c.Query("exempt")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			response.Error(c, http.StatusBadRequest, "invalidExempt", "exempt 必须是布尔值")
			return
		}
		filter.Exempt = &value
	}
	values, total, err := h.service.List(c.Request.Context(), filter, page, pageSize)
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]probeResponse, 0, len(values))
	for _, view := range values {
		items = append(items, newProbeResponse(view))
	}
	response.Success(c, http.StatusOK, gin.H{"items": items, "page": page, "pageSize": pageSize, "total": total})
}

func (h *Handler) summary(c *gin.Context) {
	value, err := h.service.Summary(c.Request.Context())
	if err != nil {
		writeError(c, err)
		return
	}
	enabled := h.service.Enabled()
	response.Success(c, http.StatusOK, gin.H{
		"summary": value,
		// Surface the gate's own switch here so the panel can say why nothing
		// is being blocked, instead of the operator guessing at config.yaml.
		"enabled":    enabled,
		"staleAfter": h.service.StaleAfter().String(),
	})
}

// sweep runs one bounded scan pass. The panel calls it for an on-demand
// re-check; the periodic loop calls the same service method on a schedule.
func (h *Handler) sweep(c *gin.Context) {
	limit, err := boundedInt(c.Query("limit"), 50, maxSweepAccounts)
	if err != nil {
		response.Error(c, http.StatusBadRequest, "invalidLimit", "limit 必须是 1 到 200 的整数")
		return
	}
	result, err := h.service.RunScanWithLimit(c.Request.Context(), limit)
	if err != nil {
		writeError(c, err)
		return
	}
	response.Success(c, http.StatusOK, result)
}

type probeManyRequest struct {
	AccountIDs []uint64 `json:"accountIds"`
}

func (h *Handler) probeMany(c *gin.Context) {
	var body probeManyRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		response.Error(c, http.StatusBadRequest, "invalidBody", "请求体必须是 {\"accountIds\":[...]} ")
		return
	}
	if len(body.AccountIDs) == 0 {
		response.Error(c, http.StatusBadRequest, "emptySelection", "请至少选择一个账号")
		return
	}
	if len(body.AccountIDs) > maxManualProbes {
		response.Error(c, http.StatusBadRequest, "tooManyAccounts", "单次最多重测 20 个账号")
		return
	}
	ctx, cancel := contextWithTimeout(c, maxProbeWait)
	defer cancel()
	results := make([]probeResponse, 0, len(body.AccountIDs))
	for _, accountID := range body.AccountIDs {
		probe, err := h.service.ProbeOne(ctx, accountID)
		if err != nil {
			if ctx.Err() != nil {
				// The request budget ran out mid-batch. Report what finished
				// instead of discarding real probe results.
				response.Success(c, http.StatusOK, gin.H{"items": results, "timedOut": true})
				return
			}
			writeError(c, err)
			return
		}
		results = append(results, probeResponse{
			AccountID: probe.AccountID, Verdict: string(probe.Verdict), Score: probe.Score,
			Attempts: probe.Attempts, Model: probe.Model, AnswerTail: probe.AnswerTail,
			CheckedAt: probe.CheckedAt, NextCheckAt: probe.NextCheckAt, Exempt: probe.Exempt,
		})
	}
	response.Success(c, http.StatusOK, gin.H{"items": results, "timedOut": false})
}

func (h *Handler) probeOne(c *gin.Context) {
	accountID, ok := accountIDParam(c)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(c, maxProbeWait)
	defer cancel()
	probe, err := h.service.ProbeOne(ctx, accountID)
	if err != nil {
		writeError(c, err)
		return
	}
	response.Success(c, http.StatusOK, gin.H{
		"accountId": probe.AccountID, "verdict": string(probe.Verdict), "score": probe.Score,
		"attempts": probe.Attempts, "model": probe.Model, "answerTail": probe.AnswerTail,
		"checkedAt": probe.CheckedAt, "nextCheckAt": probe.NextCheckAt, "exempt": probe.Exempt,
	})
}

type setExemptRequest struct {
	Exempt bool `json:"exempt"`
}

// setExempt toggles the manual release. It is the escape hatch for the one
// situation the gate cannot resolve on its own: an account that is genuinely
// fine but keeps failing the logic question.
func (h *Handler) setExempt(c *gin.Context) {
	accountID, ok := accountIDParam(c)
	if !ok {
		return
	}
	var body setExemptRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		response.Error(c, http.StatusBadRequest, "invalidBody", "请求体必须是 {\"exempt\":true|false}")
		return
	}
	probe, err := h.service.SetExempt(c.Request.Context(), accountID, body.Exempt)
	if err != nil {
		writeError(c, err)
		return
	}
	response.Success(c, http.StatusOK, gin.H{
		"accountId": probe.AccountID, "verdict": string(probe.Verdict), "exempt": probe.Exempt,
		"updatedAt": probe.UpdatedAt,
	})
}

func accountIDParam(c *gin.Context) (uint64, bool) {
	raw := strings.TrimSpace(c.Param("id"))
	id, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || id == 0 {
		response.Error(c, http.StatusBadRequest, "invalidAccountId", "账号 ID 必须是正整数")
		return 0, false
	}
	return id, true
}

func pagination(c *gin.Context) (int, int) {
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 {
		page = 1
	}
	pageSize, err := strconv.Atoi(c.DefaultQuery("pageSize", "20"))
	if err != nil || pageSize < 1 {
		pageSize = 20
	}
	// Mirrors the repository ceiling so the response's pageSize always equals
	// what was actually read.
	if pageSize > 200 {
		pageSize = 200
	}
	return page, pageSize
}

func boundedInt(raw string, fallback, max int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > max {
		return 0, errInvalidLimit
	}
	return value, nil
}

var errInvalidLimit = errors.New("invalid limit")

func writeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, repository.ErrNotFound):
		response.Error(c, http.StatusNotFound, "notFound", "账号不存在")
	case errors.Is(err, egressapp.ErrInvalidInput):
		response.Error(c, http.StatusBadRequest, "invalidInput", err.Error())
	case errors.Is(err, iqapp.ErrNotFound):
		response.Error(c, http.StatusNotFound, "verdictNotFound", "该账号尚无智商检测结论")
	default:
		response.Error(c, http.StatusInternalServerError, "iqFailed", err.Error())
	}
}
