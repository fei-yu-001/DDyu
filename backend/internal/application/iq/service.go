// Package iq implements the "智商检测" gate: a periodic, account-targeted
// logic probe whose verdict decides whether an account is allowed into
// automatic routing.
//
// The gate has exactly two independent fail-open guarantees, both of which live
// outside this package so they cannot drift between here and the selector:
//
//  1. account.IQProbe.Excludes is the single definition of "this verdict
//     currently blocks the account". Only a *fresh, un-exempted* fail blocks.
//     Unknown, stale, never-tested and manually exempted accounts route
//     normally.
//  2. The selector's pool floor releases the gate's exclusions when it would
//     otherwise empty the whole provider pool. No scan can take the pool down.
//
// Grading reuses the egress quality prober's ExpectedMatched verdict rather than
// re-parsing answers. A second, independently-written grader is the one thing
// that could silently disagree with the measurements this gate is built on.
package iq

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	egressapp "github.com/chenyme/grok2api/backend/internal/application/egress"
	accountdomain "github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/repository"
)

const (
	// IQPrompt is owned by this package, not read from the egress quality-guard
	// profile file. An administrator editing the p-2 profile must not be able to
	// weaken, break, or silently repoint the routing gate.
	//
	// The wording matters as much as the ownership. An earlier version stated the
	// same shape of problem in prose ("exactly one round apple, one round peach,
	// all oranges round") without ever bounding how many oranges there are. That
	// question has no well-defined minimum, so the model deliberated past the
	// 5-minute first-output grace and then answered 3 or 4 — verdicts that looked
	// like degradation but measured nothing. The count table below makes the
	// problem well-posed with a unique answer, and 29 is its exact value: the
	// largest draw with no differing-shape apple/peach pair is 7+9+12 = 28
	// (all round apples, all round peaches, all watermelons).
	//
	// Keep the table. Removing it re-creates an unanswerable question.
	IQPrompt = "不使用任何外部工具回答以下问题：在一个黑色的袋子里放有三种口味的糖果，" +
		"每种糖果有两种不同的形状（圆形和五角星形，不同的形状靠手感可以分辨）。" +
		"现已知不同口味的糖和不同形状的数量统计如下表。" +
		"参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有" +
		"不同形状的苹果味和桃子味的糖？（同时手中有圆形苹果味匹配五角星桃子味糖果，" +
		"或者有圆形桃子味匹配五角星苹果味糖果都满足要求）\n\n" +
		"        苹果味  桃子味  西瓜味\n" +
		"圆形       7      9      8\n" +
		"五角星形   7      6      4\n\n" +
		"最后一行只输出：答案：<数字>"
	// IQExpected matches the final answer line. MatchExpected applies it to the
	// full visible text, exactly as the p-2 profile does.
	IQExpected = `答案[:：]\s*\**\s*29\b`
	// IQMatchMode is regex so IQExpected is interpreted as a pattern.
	IQMatchMode = "regex"

	// IQAttemptsFirstPass is how many tries a correct-on-first-try account
	// costs. A healthy grok-4.7 account answers this right ~95% of the time
	// (19/20 baseline, 2026-09-30), so the common case stays a single probe.
	IQAttemptsFirstPass = 1
	// IQMaxAttempts bounds the retry path. Two correct out of three keeps the
	// false-fail rate on a healthy account at ~0.25% while still costing at
	// most three probes for a genuinely degraded one.
	IQMaxAttempts = 3
	// IQPassVotes is how many of the attempts must match to clear the account.
	IQPassVotes = 2

	// DefaultProbeClientKeyID is the internal [system] Egress Quality Guard key.
	// It is configured, not hard-coded, so a deployment can point at its own.
	DefaultIQMaxOutputTokens = 2048
	DefaultIQMaxPerRun       = 50
	DefaultIQConcurrency     = 4
	// IQScanLockTTL bounds the cross-instance mutex held for one scan. It must
	// exceed the longest plausible scan so two instances never overlap, but stay
	// well under the scan interval so a crashed holder is replaced quickly.
	IQScanLockTTL = 30 * time.Minute
)

// ErrNotFound is returned when an account has no stored verdict.
var ErrNotFound = errors.New("智商检测结论不存在")

// ScanResult summarizes one pass of the periodic scan. Skipped means another
// scan (or the gate itself) made the run unnecessary, not that the pool is
// clean — the distinction matters because "scanned 0, all healthy" and
// "did not run" look identical if the field is dropped.
type ScanResult struct {
	Total      int       `json:"total"`
	Pass       int       `json:"pass"`
	Fail       int       `json:"fail"`
	Unknown    int       `json:"unknown"`
	Failed     int       `json:"failed"`
	Skipped    bool      `json:"skipped"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
}

func (r *ScanResult) record(verdict accountdomain.IQVerdict) {
	switch verdict {
	case accountdomain.IQVerdictPass:
		r.Pass++
	case accountdomain.IQVerdictFail:
		r.Fail++
	default:
		r.Unknown++
	}
}

// IQRepository is the narrow persistence boundary, defined in repository/iq.go.
// The IQ service depends on this rather than the fat AccountRepository so the
// dozens of AccountRepository test stubs stay untouched.
type IQRepository = repository.IQRepository

// Prober is the gateway's account-targeted quality prober.
type Prober interface {
	ProbeEgressQuality(ctx context.Context, nodeID uint64, input egressapp.QualityProbeInput) (egressapp.QualityProbeResult, error)
}

// Config is the runtime configuration, sourced from provider settings.
type Config struct {
	Enabled         bool
	StaleAfter      time.Duration
	Interval        time.Duration
	RetryInterval   time.Duration
	MaxPerRun       int
	Concurrency     int
	Model           string
	MaxOutputTokens int
	// ClientKeyID is the internal key the probes bill against. Required.
	ClientKeyID uint64
	// EgressNodeID is the fallback probe node for accounts that have no
	// concrete egress binding; a bound account always uses its own node.
	EgressNodeID uint64
}

func (c Config) withDefaults() Config {
	if c.StaleAfter <= 0 {
		c.StaleAfter = accountdomain.DefaultIQStaleAfter
	}
	if c.Interval <= 0 {
		c.Interval = accountdomain.DefaultIQCheckInterval
	}
	if c.RetryInterval <= 0 {
		c.RetryInterval = accountdomain.DefaultIQRetryInterval
	}
	if c.MaxPerRun <= 0 {
		c.MaxPerRun = DefaultIQMaxPerRun
	}
	if c.Concurrency <= 0 {
		c.Concurrency = DefaultIQConcurrency
	}
	if c.MaxOutputTokens <= 0 {
		c.MaxOutputTokens = DefaultIQMaxOutputTokens
	}
	c.Model = strings.TrimSpace(c.Model)
	return c
}

// Service owns verdict production. It never reads the verdict side of the gate:
// the selector does, through RoutingCandidate and the invalidation overlay.
type Service struct {
	repo   IQRepository
	prober Prober
	logger *slog.Logger

	mu     sync.RWMutex
	config Config

	// running guards against overlapping manual scans. The periodic loop holds
	// a cross-instance lock; this guards the single process, because a manual
	// probe fired from the panel would otherwise race the loop.
	running bool
}

// NewService builds the service. A nil logger is tolerated so tests stay terse.
func NewService(repo IQRepository, prober Prober, logger *slog.Logger) *Service {
	return &Service{
		repo:   repo,
		prober: prober,
		logger: logger,
		config: Config{StaleAfter: accountdomain.DefaultIQStaleAfter, Interval: accountdomain.DefaultIQCheckInterval, RetryInterval: accountdomain.DefaultIQRetryInterval},
	}
}

// SetConfig swaps the runtime configuration. It is safe to call concurrently with
// in-flight scans; a scan takes a snapshot when it starts.
func (s *Service) SetConfig(value Config) {
	s.mu.Lock()
	s.config = value.withDefaults()
	s.mu.Unlock()
}

func (s *Service) settings() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.config.withDefaults()
}

// StaleAfter reports the effective fail-open window. The handler and the
// selector's summary counter both need it so their numbers cannot disagree.
func (s *Service) StaleAfter() time.Duration { return s.settings().StaleAfter }

// Enabled reports whether the gate is switched on. The panel shows it so an
// operator can tell "nothing is blocked" from "the gate is off".
func (s *Service) Enabled() bool { return s.settings().Enabled }

// ScanConfig is the subset of Config the background loop needs to schedule
// itself. Exposing it keeps the defaults logic in one place instead of letting
// the loop re-derive them.
type ScanConfig struct {
	Enabled     bool
	Interval    time.Duration
	Concurrency int
	MaxPerRun   int
}

func (s *Service) ScanConfig() ScanConfig {
	cfg := s.settings()
	return ScanConfig{Enabled: cfg.Enabled, Interval: cfg.Interval, Concurrency: cfg.Concurrency, MaxPerRun: cfg.MaxPerRun}
}

// VerdictFor returns the stored verdict for one account.
func (s *Service) VerdictFor(ctx context.Context, accountID uint64) (accountdomain.IQProbe, error) {
	return s.repo.GetIQProbe(ctx, accountID)
}

// List returns a page of the administrator verdict table.
func (s *Service) List(ctx context.Context, filter repository.IQProbeListFilter, page, pageSize int) ([]repository.IQProbeView, int64, error) {
	if filter.StaleAfter <= 0 {
		filter.StaleAfter = s.StaleAfter()
	}
	return s.repo.ListIQProbePage(ctx, filter, page, pageSize)
}

// Summary returns the panel counters. Blocking uses the same rule the selector
// uses, so it answers "how many accounts is the gate holding out right now".
func (s *Service) Summary(ctx context.Context) (repository.IQProbeSummary, error) {
	return s.repo.SummarizeIQProbes(ctx, s.StaleAfter())
}

// SetExempt toggles the manual override. It deliberately leaves the verdict
// untouched so an administrator can release an account immediately and still
// see why it was failing.
func (s *Service) SetExempt(ctx context.Context, accountID uint64, exempt bool) (accountdomain.IQProbe, error) {
	if accountID == 0 {
		return accountdomain.IQProbe{}, fmt.Errorf("%w: 账号 ID 不能为空", egressapp.ErrInvalidInput)
	}
	now := time.Now().UTC()
	if err := s.repo.SetIQExempt(ctx, accountID, exempt, now); err != nil {
		return accountdomain.IQProbe{}, err
	}
	probe, err := s.repo.GetIQProbe(ctx, accountID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			// Exempting an account that has never been tested has nothing to
			// exempt, but it must not be an error the operator cannot act on.
			return accountdomain.IQProbe{AccountID: accountID, Verdict: accountdomain.IQVerdictUnknown, Exempt: exempt, UpdatedAt: now}, nil
		}
		return accountdomain.IQProbe{}, err
	}
	return probe, nil
}

// RunScan probes every due account, up to the configured per-run cap. It is
// safe to call from the periodic loop; an overlapping call returns immediately
// rather than double-charging the upstream.
func (s *Service) RunScan(ctx context.Context) (ScanResult, error) {
	return s.runScan(ctx, 0)
}

// RunScanWithLimit is the panel's on-demand sweep. limit overrides the
// configured MaxPerRun but is still bounded by the caller's own cap, because
// each account costs up to three real model calls.
func (s *Service) RunScanWithLimit(ctx context.Context, limit int) (ScanResult, error) {
	return s.runScan(ctx, limit)
}

func (s *Service) runScan(ctx context.Context, limitOverride int) (ScanResult, error) {
	cfg := s.settings()
	if !cfg.Enabled {
		return ScanResult{Skipped: true}, nil
	}
	if cfg.ClientKeyID == 0 {
		// Fail open, loudly: without a client key no probe can be billed, and a
		// silent no-op would look like "scanned, all healthy".
		return ScanResult{}, fmt.Errorf("智商检测未配置内部 Client Key")
	}
	if cfg.Model == "" {
		return ScanResult{}, fmt.Errorf("智商检测未配置检测模型")
	}
	if !s.beginScan() {
		return ScanResult{Skipped: true}, nil
	}
	defer s.endScan()

	limit := cfg.MaxPerRun
	if limitOverride > 0 {
		limit = limitOverride
	}
	targets, err := s.repo.ListDueIQProbeTargets(ctx, time.Now().UTC(), limit)
	if err != nil {
		return ScanResult{}, err
	}
	result := ScanResult{Total: len(targets), StartedAt: time.Now().UTC()}
	if len(targets) == 0 {
		result.FinishedAt = time.Now().UTC()
		return result, nil
	}

	workers := min(cfg.Concurrency, len(targets))
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		nodeID := target.EgressNodeID
		if nodeID == 0 {
			nodeID = cfg.EgressNodeID
		}
		if nodeID == 0 {
			// A targeted probe cannot locate an egress for an unbound account
			// with no configured fallback. Record it as unknown so the panel
			// shows why, instead of silently dropping the account forever.
			s.recordUnprobed(ctx, target.AccountID, cfg, "账号未绑定出口节点且未配置兜底节点")
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(target repository.IQProbeTarget, nodeID uint64) {
			defer wg.Done()
			defer func() { <-sem }()
			probe, err := s.probeAccount(ctx, target.AccountID, nodeID, cfg)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				result.Failed++
				s.log().Warn("iq_probe_failed", "account_id", target.AccountID, "error", err)
				return
			}
			result.record(probe.Verdict)
		}(target, nodeID)
	}
	wg.Wait()
	result.FinishedAt = time.Now().UTC()
	return result, nil
}

// ProbeOne re-tests a single account immediately, regardless of its schedule.
// This is the panel's per-row action and the sweep trigger.
func (s *Service) ProbeOne(ctx context.Context, accountID uint64) (accountdomain.IQProbe, error) {
	if accountID == 0 {
		return accountdomain.IQProbe{}, fmt.Errorf("%w: 账号 ID 不能为空", egressapp.ErrInvalidInput)
	}
	cfg := s.settings()
	if cfg.ClientKeyID == 0 || cfg.Model == "" {
		return accountdomain.IQProbe{}, fmt.Errorf("智商检测未配置内部 Client Key 或检测模型")
	}
	target, err := s.repo.GetIQProbeTarget(ctx, accountID)
	if err != nil {
		return accountdomain.IQProbe{}, err
	}
	nodeID := target.EgressNodeID
	if nodeID == 0 {
		nodeID = cfg.EgressNodeID
	}
	if nodeID == 0 {
		return accountdomain.IQProbe{}, fmt.Errorf("账号 %d 未绑定出口节点且未配置兜底节点", accountID)
	}
	return s.probeAccount(ctx, accountID, nodeID, cfg)
}

// probeAccount runs the graded attempt sequence and persists the verdict.
func (s *Service) probeAccount(ctx context.Context, accountID, nodeID uint64, cfg Config) (accountdomain.IQProbe, error) {
	var (
		passed  int
		failed  int
		errored int
		tails   []string
		lastID  string
	)
	for attempt := 1; attempt <= IQMaxAttempts; attempt++ {
		result, err := s.prober.ProbeEgressQuality(ctx, nodeID, egressapp.QualityProbeInput{
			ClientKeyID: cfg.ClientKeyID, AccountID: accountID, Model: cfg.Model,
			Prompt: IQPrompt, Expected: IQExpected, MatchMode: IQMatchMode,
			RequireThinking: true, MaxOutputTokens: cfg.MaxOutputTokens,
		})
		if err != nil {
			// A transport/upstream failure says nothing about the account's
			// intelligence, so it must not be graded as a wrong answer.
			errored++
			s.log().Warn("iq_attempt_error", "account_id", accountID, "attempt", attempt, "error", err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if result.ExpectedMatched {
			passed++
		} else {
			failed++
		}
		if result.RequestID != "" {
			lastID = result.RequestID
		}
		if tail := strings.TrimSpace(result.AnswerTail); tail != "" {
			tails = append(tails, tail)
		}
		// Stop as soon as the verdict cannot change. On a healthy account this
		// fires after the first answer, which is the common case (~95%) and is
		// what keeps a full-pool scan affordable.
		if (passed >= 1 && failed == 0) || passed >= IQPassVotes || failed >= IQPassVotes {
			break
		}
	}

	verdict := grade(passed, failed, errored)
	now := time.Now().UTC()
	probe := accountdomain.IQProbe{
		AccountID: accountID, Verdict: verdict, Score: score(passed, failed, errored),
		Attempts: passed + failed, Model: cfg.Model, AnswerTail: lastTail(tails),
		LastRequestID: lastID, CheckedAt: now, UpdatedAt: now,
		// A pass is trusted for the full interval; a fail or an unknown is
		// re-checked sooner so a degraded account can recover quickly.
		NextCheckAt: now.Add(s.nextDelay(cfg, verdict)),
	}
	// Preserve a manual exemption across a re-probe: an operator who released
	// an account deliberately should not have it silently re-blocked.
	if existing, err := s.repo.GetIQProbe(ctx, accountID); err == nil {
		probe.Exempt = existing.Exempt
	} else if !errors.Is(err, repository.ErrNotFound) {
		return accountdomain.IQProbe{}, err
	}
	if err := s.repo.SaveIQProbe(ctx, probe); err != nil {
		return accountdomain.IQProbe{}, err
	}
	s.log().Info("iq_probe_recorded", "account_id", accountID, "verdict", verdict,
		"passed", passed, "failed", failed, "errored", errored)
	return probe, nil
}

// grade maps an attempt tally onto a verdict.
//
// The shape is deliberately asymmetric: a transport error is never evidence of
// degradation, so an account whose probes all failed to reach upstream lands on
// unknown (which routes normally), not on fail.
//
// A clean first-try pass is its own verdict rather than needing a confirming
// second answer. That is what makes a healthy account cost exactly one probe
// (~95% of them, per the 2026-09-30 baseline) and is what lets a 200-account
// pool be scanned at all. Only an account that got the first answer wrong enters
// the 2-of-3 regime.
func grade(passed, failed, errored int) accountdomain.IQVerdict {
	if passed >= IQPassVotes {
		return accountdomain.IQVerdictPass
	}
	if passed >= 1 && failed == 0 {
		return accountdomain.IQVerdictPass
	}
	if failed >= IQPassVotes {
		return accountdomain.IQVerdictFail
	}
	return accountdomain.IQVerdictUnknown
}

func score(passed, failed, errored int) float64 {
	total := passed + failed + errored
	if total == 0 {
		return 0
	}
	return float64(passed) / float64(total)
}

func (s *Service) nextDelay(cfg Config, verdict accountdomain.IQVerdict) time.Duration {
	if verdict == accountdomain.IQVerdictPass {
		return cfg.Interval
	}
	return cfg.RetryInterval
}

func lastTail(tails []string) string {
	for i := len(tails) - 1; i >= 0; i-- {
		if tails[i] != "" {
			return tails[i]
		}
	}
	return ""
}

// recordUnprobed persists an unknown verdict for an account that could not be
// probed at all, so the panel shows a reason instead of a blank row.
func (s *Service) recordUnprobed(ctx context.Context, accountID uint64, cfg Config, reason string) {
	now := time.Now().UTC()
	probe := accountdomain.IQProbe{
		AccountID: accountID, Verdict: accountdomain.IQVerdictUnknown, Model: cfg.Model,
		AnswerTail: truncateRunes(reason, 512), CheckedAt: now, UpdatedAt: now,
		NextCheckAt: now.Add(cfg.RetryInterval),
	}
	if existing, err := s.repo.GetIQProbe(ctx, accountID); err == nil {
		probe.Exempt = existing.Exempt
	}
	if err := s.repo.SaveIQProbe(ctx, probe); err != nil {
		s.log().Warn("iq_probe_record_failed", "account_id", accountID, "error", err)
	}
}

func (s *Service) beginScan() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return false
	}
	s.running = true
	return true
}

func (s *Service) endScan() {
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
}

func (s *Service) log() *slog.Logger {
	if s.logger == nil {
		return slog.Default()
	}
	return s.logger
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
