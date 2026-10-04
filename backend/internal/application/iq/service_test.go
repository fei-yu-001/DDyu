package iq

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	egressapp "github.com/chenyme/grok2api/backend/internal/application/egress"
	accountdomain "github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/repository"
)

// fakeProber replays a scripted sequence of attempts per account. It records the
// node each probe was forced onto, which is the only way to assert that an
// account's own bound egress node wins over the configured fallback.
type fakeProber struct {
	mu      sync.Mutex
	scripts map[uint64][]attempt
	calls   map[uint64]int
	nodes   map[uint64]uint64
	inputs  []egressapp.QualityProbeInput
}

type attempt struct {
	matched bool
	err     error
}

func newFakeProber() *fakeProber {
	return &fakeProber{scripts: map[uint64][]attempt{}, calls: map[uint64]int{}, nodes: map[uint64]uint64{}}
}

func (p *fakeProber) script(accountID uint64, attempts ...attempt) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scripts[accountID] = attempts
}

func (p *fakeProber) ProbeEgressQuality(_ context.Context, nodeID uint64, input egressapp.QualityProbeInput) (egressapp.QualityProbeResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inputs = append(p.inputs, input)
	id := input.AccountID
	p.nodes[id] = nodeID
	index := p.calls[id]
	p.calls[id] = index + 1
	// An account with no script behaves like a healthy one: right first try.
	if len(p.scripts[id]) == 0 {
		return egressapp.QualityProbeResult{ExpectedMatched: true, RequestID: "ok"}, nil
	}
	if index >= len(p.scripts[id]) {
		index = len(p.scripts[id]) - 1
	}
	item := p.scripts[id][index]
	if item.err != nil {
		return egressapp.QualityProbeResult{}, item.err
	}
	return egressapp.QualityProbeResult{ExpectedMatched: item.matched, RequestID: "r", AnswerTail: "答案：29"}, nil
}

func (p *fakeProber) callCount(accountID uint64) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[accountID]
}

func (p *fakeProber) nodeFor(accountID uint64) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.nodes[accountID]
}

func (p *fakeProber) lastInput() egressapp.QualityProbeInput {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inputs[len(p.inputs)-1]
}

// fakeRepo is an in-memory IQRepository. It implements only the narrow interface
// this package depends on, and is deliberately dumb about due-time filtering:
// the SQL is responsible for that, so these tests assert the service's own
// behaviour rather than re-testing the query.
type fakeRepo struct {
	mu     sync.Mutex
	probes map[uint64]accountdomain.IQProbe
	target []repository.IQProbeTarget
	saved  []accountdomain.IQProbe
}

func newFakeRepo(targets ...repository.IQProbeTarget) *fakeRepo {
	return &fakeRepo{probes: map[uint64]accountdomain.IQProbe{}, target: targets}
}

func (r *fakeRepo) GetIQProbe(_ context.Context, accountID uint64) (accountdomain.IQProbe, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	value, ok := r.probes[accountID]
	if !ok {
		return accountdomain.IQProbe{}, repository.ErrNotFound
	}
	return value, nil
}

func (r *fakeRepo) SaveIQProbe(_ context.Context, value accountdomain.IQProbe) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.probes[value.AccountID] = value
	r.saved = append(r.saved, value)
	return nil
}

func (r *fakeRepo) SetIQExempt(_ context.Context, accountID uint64, exempt bool, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	value := r.probes[accountID]
	value.AccountID, value.Exempt, value.UpdatedAt = accountID, exempt, now
	r.probes[accountID] = value
	return nil
}

func (r *fakeRepo) ListDueIQProbeTargets(_ context.Context, _ time.Time, limit int) ([]repository.IQProbeTarget, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit > 0 && len(r.target) > limit {
		return r.target[:limit], nil
	}
	return r.target, nil
}

func (r *fakeRepo) GetIQProbeTarget(_ context.Context, accountID uint64) (repository.IQProbeTarget, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, item := range r.target {
		if item.AccountID == accountID {
			return item, nil
		}
	}
	return repository.IQProbeTarget{AccountID: accountID}, nil
}

func (r *fakeRepo) ListIQProbePage(context.Context, repository.IQProbeListFilter, int, int) ([]repository.IQProbeView, int64, error) {
	return nil, 0, nil
}

func (r *fakeRepo) SummarizeIQProbes(context.Context, time.Duration) (repository.IQProbeSummary, error) {
	return repository.IQProbeSummary{}, nil
}

func newTestService(t *testing.T, repo IQRepository, prober Prober) *Service {
	t.Helper()
	service := NewService(repo, prober, nil)
	service.SetConfig(Config{
		Enabled: true, StaleAfter: 72 * time.Hour, Interval: 6 * time.Hour,
		RetryInterval: time.Hour, MaxPerRun: 50, Concurrency: 1,
		Model: "grok-4.7", EgressNodeID: 26, ClientKeyID: 1, MaxOutputTokens: 512,
	})
	return service
}

// The grading table is the contract the whole gate rests on, and the asymmetry
// is the part most likely to be "simplified" into a bug later: a transport
// failure must never read as a wrong answer.
func TestGrade(t *testing.T) {
	cases := []struct {
		name                    string
		passed, failed, errored int
		want                    accountdomain.IQVerdict
	}{
		{"first try correct", 1, 0, 0, accountdomain.IQVerdictPass},
		{"wrong twice", 0, 2, 0, accountdomain.IQVerdictFail},
		{"two of three correct", 2, 1, 0, accountdomain.IQVerdictPass},
		{"two of three wrong", 0, 2, 1, accountdomain.IQVerdictFail},
		{"split with no majority", 1, 1, 1, accountdomain.IQVerdictUnknown},
		// The fail-open guarantee: an account whose probes never reached
		// upstream is not evidence of degradation, so it must not be blocked.
		{"all transport errors", 0, 0, 3, accountdomain.IQVerdictUnknown},
		{"errors never outvote a pass", 2, 0, 1, accountdomain.IQVerdictPass},
		{"errors never outvote a fail", 0, 2, 1, accountdomain.IQVerdictFail},
		{"nothing happened", 0, 0, 0, accountdomain.IQVerdictUnknown},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			if got := grade(item.passed, item.failed, item.errored); got != item.want {
				t.Fatalf("grade(%d,%d,%d) = %q, want %q", item.passed, item.failed, item.errored, got, item.want)
			}
		})
	}
}

// A healthy account must cost exactly one probe, otherwise a 200-account pool
// cannot be scanned in a reasonable time.
func TestProbeAccountStopsAfterFirstCorrectAnswer(t *testing.T) {
	prober := newFakeProber()
	prober.script(1, attempt{matched: true})
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26})
	probe, err := newTestService(t, repo, prober).probeAccount(context.Background(), 1, 26, Config{
		Model: "grok-4.7", Interval: 6 * time.Hour, RetryInterval: time.Hour, ClientKeyID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if prober.callCount(1) != 1 {
		t.Fatalf("probe calls = %d, want 1 — a healthy account must not be re-probed", prober.callCount(1))
	}
	if probe.Verdict != accountdomain.IQVerdictPass {
		t.Fatalf("verdict = %q, want pass", probe.Verdict)
	}
}

// 2-of-3 means a single wrong answer on an otherwise healthy account must not
// block it — the retry has to actually happen.
// Once an account has answered wrong, it is in the 2-of-3 regime: a second
// correct answer is needed to clear it, so the third probe must actually run.
func TestProbeAccountRetriesBeforeFailing(t *testing.T) {
	prober := newFakeProber()
	prober.script(1, attempt{matched: false}, attempt{matched: true})
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26})
	probe, err := newTestService(t, repo, prober).probeAccount(context.Background(), 1, 26, Config{
		Model: "grok-4.7", Interval: 6 * time.Hour, RetryInterval: time.Hour, ClientKeyID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if prober.callCount(1) != 3 {
		t.Fatalf("probe calls = %d, want 3", prober.callCount(1))
	}
	if probe.Verdict != accountdomain.IQVerdictPass {
		t.Fatalf("verdict = %q, want pass — one wrong answer must not block a healthy account", probe.Verdict)
	}
}

func TestProbeAccountFailsAfterTwoWrongAnswers(t *testing.T) {
	prober := newFakeProber()
	prober.script(1, attempt{matched: false}, attempt{matched: false}, attempt{matched: true})
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26})
	probe, err := newTestService(t, repo, prober).probeAccount(context.Background(), 1, 26, Config{
		Model: "grok-4.7", Interval: 6 * time.Hour, RetryInterval: time.Hour, ClientKeyID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The third attempt must not run: the verdict can no longer change, and
	// running it would burn quota on an account already known to be degraded.
	if prober.callCount(1) != 2 {
		t.Fatalf("probe calls = %d, want 2 — grading must stop once the verdict is decided", prober.callCount(1))
	}
	if probe.Verdict != accountdomain.IQVerdictFail {
		t.Fatalf("verdict = %q, want fail", probe.Verdict)
	}
}

// Regression: a re-probe must not silently un-exempt an account the operator
// deliberately released, or the next scan would re-block it behind their back.
func TestProbeAccountPreservesExemption(t *testing.T) {
	prober := newFakeProber()
	prober.script(1, attempt{matched: false}, attempt{matched: false})
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26})
	if err := repo.SaveIQProbe(context.Background(), accountdomain.IQProbe{
		AccountID: 1, Verdict: accountdomain.IQVerdictFail, Exempt: true,
	}); err != nil {
		t.Fatal(err)
	}
	probe, err := newTestService(t, repo, prober).probeAccount(context.Background(), 1, 26, Config{
		Model: "grok-4.7", Interval: 6 * time.Hour, RetryInterval: time.Hour, ClientKeyID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !probe.Exempt {
		t.Fatal("a re-probe cleared the manual exemption")
	}
}

func TestNextDelayShorterForUnhealthyVerdicts(t *testing.T) {
	service := &Service{}
	cfg := Config{Interval: 6 * time.Hour, RetryInterval: time.Hour}
	if got := service.nextDelay(cfg, accountdomain.IQVerdictPass); got != 6*time.Hour {
		t.Fatalf("pass delay = %v, want 6h", got)
	}
	for _, verdict := range []accountdomain.IQVerdict{accountdomain.IQVerdictFail, accountdomain.IQVerdictUnknown} {
		if got := service.nextDelay(cfg, verdict); got != time.Hour {
			t.Fatalf("%s delay = %v, want 1h — a degraded account must be re-checked sooner", verdict, got)
		}
	}
}

// ProbeEgressQuality rejects nodeID 0 when an account is forced, so the account's
// own bound node has to be threaded through rather than defaulted to the
// configured fallback.
func TestProbeUsesAccountsBoundEgressNode(t *testing.T) {
	prober := newFakeProber()
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 7, EgressNodeID: 26})
	service := newTestService(t, repo, prober)
	if _, err := service.ProbeOne(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	if got := prober.nodeFor(7); got != 26 {
		t.Fatalf("probe node = %d, want 26 (the account's bound node)", got)
	}
}

// The prompt and the grading regex are package-owned on purpose: an admin
// editing the p-2 egress profile must not be able to weaken the routing gate.
// The prompt must stay a WELL-POSED question with the unique answer 29.
//
// This is not a cosmetic guard. A prose version of this problem ("exactly one
// round apple, one round peach, all oranges round") never bounds the number of
// oranges, so it has no well-defined minimum: the model deliberated past the
// 5-minute first-output grace and then answered 3 or 4. Those verdicts looked
// like account degradation but measured nothing at all, and they were what first
// put accounts on the block.
func TestIQPromptIsWellPosedWithAUniqueAnswer(t *testing.T) {
	// The table is what makes the minimum computable. Losing it re-creates an
	// unanswerable question.
	for _, fragment := range []string{"苹果味  桃子味  西瓜味", "圆形       7      9      8", "五角星形   7      6      4"} {
		if !strings.Contains(IQPrompt, fragment) {
			t.Fatalf("IQPrompt is missing the count table row %q; the question is not well-posed without it", fragment)
		}
	}
	// Recompute the answer from the table the prompt actually carries, rather
	// than trusting the constant. A wrong expected value would fail every
	// healthy account and the pool floor would be the only thing hiding it.
	apple := map[string]int{"r": 7, "s": 7}
	peach := map[string]int{"r": 9, "s": 6}
	water := 8 + 4 // watermelons are irrelevant to the pair, only to the count
	// The largest draw that still fails to contain a differing-shape
	// apple/peach pair: all round apples + all round peaches + all watermelons.
	worst := apple["r"] + peach["r"] + water
	for _, candidate := range []int{apple["s"] + peach["s"] + water, apple["r"] + apple["s"] + water, peach["r"] + peach["s"] + water} {
		if candidate > worst {
			worst = candidate
		}
	}
	if want := worst + 1; want != 29 {
		t.Fatalf("the table in IQPrompt yields %d, but IQExpected is graded against 29", want)
	}
}

// The answer the prompt asks for must be exactly what IQExpected accepts,
// otherwise every probe fails open as "unknown" and the gate never binds.
func TestIQExpectedAgreesWithThePrompt(t *testing.T) {
	matched, err := regexp.MatchString(IQExpected, "经过分析\n答案：29")
	if err != nil {
		t.Fatal(err)
	}
	if !matched {
		t.Fatalf("IQExpected %q does not match the answer the prompt requests", IQExpected)
	}
	for _, wrong := range []string{"答案：30", "答案：28", "答案：3", "答案：4", "答案：9"} {
		if matched, _ := regexp.MatchString(IQExpected, wrong); matched {
			t.Fatalf("IQExpected wrongly accepts %q", wrong)
		}
	}
}

func TestProbeUsesPackageOwnedPromptAndPattern(t *testing.T) {
	prober := newFakeProber()
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26})
	service := newTestService(t, repo, prober)
	if _, err := service.ProbeOne(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	input := prober.lastInput()
	if input.Prompt != IQPrompt {
		t.Fatalf("prompt = %q, want the package-owned IQPrompt", input.Prompt)
	}
	if input.Expected != IQExpected || input.MatchMode != IQMatchMode {
		t.Fatalf("grading = (%q,%q), want (%q,%q)", input.Expected, input.MatchMode, IQExpected, IQMatchMode)
	}
	if !input.RequireThinking {
		t.Fatal("RequireThinking = false — a stub that skips reasoning would grade as a healthy account")
	}
}

func TestProbeOneOnUnprobedAccountIsFailOpen(t *testing.T) {
	prober := newFakeProber()
	prober.script(1, attempt{err: errors.New("upstream 502")})
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26})
	probe, err := newTestService(t, repo, prober).ProbeOne(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if probe.Verdict != accountdomain.IQVerdictUnknown {
		t.Fatalf("verdict = %q, want unknown — a transport error is not evidence of degradation", probe.Verdict)
	}
	if probe.Excludes(time.Now().UTC(), 72*time.Hour) {
		t.Fatal("a transport-error probe must not block the account")
	}
}

func TestRunScanGradesEveryDueTarget(t *testing.T) {
	prober := newFakeProber()
	prober.script(1, attempt{matched: true})
	prober.script(2, attempt{matched: false}, attempt{matched: false})
	prober.script(3, attempt{err: errors.New("boom")})
	repo := newFakeRepo(
		repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26},
		repository.IQProbeTarget{AccountID: 2, EgressNodeID: 26},
		repository.IQProbeTarget{AccountID: 3, EgressNodeID: 26},
	)
	result, err := newTestService(t, repo, prober).RunScan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Pass != 1 || result.Fail != 1 || result.Unknown != 1 {
		t.Fatalf("pass/fail/unknown = %d/%d/%d, want 1/1/1", result.Pass, result.Fail, result.Unknown)
	}
}

// A scan that fails must not be recorded as "nothing to do", or the pool would
// silently stop being checked while the panel still shows stale verdicts.
// An empty due set is a successful no-op, not a skip: the scan genuinely ran and
// found nothing due. Reporting it as Skipped would hide the difference between
// "nothing to do" and "the gate is switched off", which the panel relies on.
func TestRunScanWithNoDueTargetsIsANoOp(t *testing.T) {
	result, err := newTestService(t, newFakeRepo(), newFakeProber()).RunScan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Skipped {
		t.Fatal("Skipped = true for an empty due set — that is indistinguishable from the gate being off")
	}
	if result.Total != 0 {
		t.Fatalf("total = %d, want 0", result.Total)
	}
}

func TestRunScanIsSkippedWhenGateIsOff(t *testing.T) {
	prober := newFakeProber()
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26})
	service := newTestService(t, repo, prober)
	service.SetConfig(Config{Enabled: false, StaleAfter: time.Hour, Model: "grok-4.7", ClientKeyID: 1})
	result, err := service.RunScan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Skipped {
		t.Fatal("Skipped = false while the gate is disabled")
	}
	if prober.callCount(1) != 0 {
		t.Fatal("a disabled gate still issued probe requests")
	}
}

// Without a client key no probe can be billed. A silent no-op here would look
// indistinguishable from "scanned the pool, everyone healthy".
func TestRunScanFailsLoudlyWithoutClientKey(t *testing.T) {
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26})
	service := newTestService(t, repo, newFakeProber())
	service.SetConfig(Config{Enabled: true, StaleAfter: time.Hour, Model: "grok-4.7"})
	if _, err := service.RunScan(context.Background()); err == nil {
		t.Fatal("RunScan succeeded with no client key; a misconfiguration would be invisible")
	}
}

func TestRunScanHonoursLimit(t *testing.T) {
	prober := newFakeProber()
	repo := newFakeRepo(
		repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26},
		repository.IQProbeTarget{AccountID: 2, EgressNodeID: 26},
		repository.IQProbeTarget{AccountID: 3, EgressNodeID: 26},
	)
	result, err := newTestService(t, repo, prober).RunScanWithLimit(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 2 {
		t.Fatalf("total = %d, want 2 — MaxPerRun must bound one round", result.Total)
	}
}

// Two overlapping scans would double-probe the same accounts and could interleave
// verdicts for the same account out of order.
func TestConcurrentScansAreSerialised(t *testing.T) {
	prober := newFakeProber()
	repo := newFakeRepo(repository.IQProbeTarget{AccountID: 1, EgressNodeID: 26})
	service := newTestService(t, repo, prober)
	if !service.beginScan() {
		t.Fatal("beginScan = false on an idle service")
	}
	if service.beginScan() {
		t.Fatal("beginScan = true while a scan is already running")
	}
	service.endScan()
	if !service.beginScan() {
		t.Fatal("beginScan = false after endScan — the guard never released")
	}
	service.endScan()
}

func TestEnabledReflectsConfig(t *testing.T) {
	repo := newFakeRepo()
	service := NewService(repo, newFakeProber(), nil)
	service.SetConfig(Config{Enabled: true, StaleAfter: time.Hour})
	if !service.Enabled() {
		t.Fatal("Enabled = false after being enabled")
	}
	service.SetConfig(Config{Enabled: false, StaleAfter: time.Hour})
	if service.Enabled() {
		t.Fatal("Enabled = true after being disabled")
	}
}
