package gateway

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/infra/persistence/relational"
	"github.com/chenyme/grok2api/backend/internal/infra/runtime/memory"
	"github.com/chenyme/grok2api/backend/internal/repository"
)

// newIQGateFixture builds a real Build pool backed by a SQLite database, so the
// candidates actually travel through ListRoutingCandidates and therefore
// through getRoutingIQProbes. A hand-built candidate slice would skip the very
// join this gate depends on.
//
// Every fixture gets a healthy fallback account alongside the one under test.
// That is not incidental: with a single-account pool the pool floor always
// fires, so a one-account fixture would silently test the floor instead of the
// gate. The healthy account carries a low priority, so if the gate stops
// excluding, the bad account wins the lease and the test fails.
func newIQGateFixture(t *testing.T, name string) (*Selector, uint64) {
	t.Helper()
	selector, ids := newIQGatePool(t, name, 1)
	return selector, ids[0]
}

func newIQGatePool(t *testing.T, name string, healthy int) (*Selector, []uint64) {
	t.Helper()
	ctx := context.Background()
	database, err := relational.OpenSQLite(ctx, filepath.Join(t.TempDir(), "iq-gate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	accounts := relational.NewAccountRepository(database)
	ids := make([]uint64, 0, healthy+1)
	// The account under test wins ties, so an un-excluded bad account is leased
	// and the test fails. Index 0 is always the subject.
	subject, _, err := accounts.UpsertByIdentity(ctx, account.Credential{
		Provider: account.ProviderBuild, Name: name, SourceKey: name, EncryptedAccessToken: "encrypted",
		Enabled: true, AuthStatus: account.AuthStatusActive, Priority: 200, MaxConcurrent: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	ids = append(ids, subject.ID)
	for i := 0; i < healthy; i++ {
		created, _, err := accounts.UpsertByIdentity(ctx, account.Credential{
			Provider: account.ProviderBuild, Name: fmt.Sprintf("%s-healthy-%d", name, i), SourceKey: fmt.Sprintf("%s-healthy-%d", name, i),
			EncryptedAccessToken: "encrypted", Enabled: true, AuthStatus: account.AuthStatusActive,
			Priority: 10, MaxConcurrent: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, created.ID)
	}
	selector := NewSelector(accounts, memory.NewConcurrencyLimiter(), memory.NewStickyStore(), nil, time.Hour, time.Second, time.Minute)
	// Gate off by default so each case opts in explicitly; that keeps a
	// regression in the default wiring from silently passing every test here.
	selector.SetIQGate(false, account.DefaultIQStaleAfter)
	return selector, ids
}

func saveIQVerdict(t *testing.T, selector *Selector, accountID uint64, probe account.IQProbe) {
	t.Helper()
	repo, ok := selector.accounts.(*relational.AccountRepository)
	if !ok {
		t.Fatalf("selector accounts = %T, want *relational.AccountRepository", selector.accounts)
	}
	if err := repo.SaveIQProbe(context.Background(), probe); err != nil {
		t.Fatal(err)
	}
}

func acquireIQ(t *testing.T, selector *Selector) (*accountLease, error) {
	t.Helper()
	return selector.Acquire(context.Background(), account.ProviderBuild, 0, "grok-test", "", "", map[uint64]bool{}, false)
}

// A fresh, un-exempted fail is the ONLY state that may block an account.
func TestIQGateExcludesFreshFail(t *testing.T) {
	selector, id := newIQGateFixture(t, "fresh-fail")
	selector.SetIQGate(true, account.DefaultIQStaleAfter)
	now := time.Now().UTC()
	saveIQVerdict(t, selector, id, account.IQProbe{
		AccountID: id, Verdict: account.IQVerdictFail, CheckedAt: now, NextCheckAt: now.Add(time.Hour), UpdatedAt: now,
	})

	lease, err := acquireIQ(t, selector)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Credential.ID == id {
		t.Fatal("a fresh un-exempted fail was leased; the gate did not exclude it")
	}
	lease.Release()
}

// The critical fail-open test. If stale verdicts ever blocked, a pool could be
// taken offline by a scan that simply stopped running — with no code change and
// no error for anyone to notice.
//
// Each state gets its own fixture on purpose. The candidate snapshot is cached,
// and these tests do not wire the invalidation observer (that wiring is
// application.go's job and is covered by the overlay test below), so mutating a
// verdict mid-test would only be observed after a reload.
func TestIQGateExcludesFailInsideStaleWindow(t *testing.T) {
	selector, id := newIQGateFixture(t, "fail-inside-window")
	selector.SetIQGate(true, 24*time.Hour)
	checked := time.Now().UTC().Add(-23 * time.Hour)
	saveIQVerdict(t, selector, id, account.IQProbe{
		AccountID: id, Verdict: account.IQVerdictFail, CheckedAt: checked,
		NextCheckAt: checked.Add(time.Hour), UpdatedAt: checked,
	})
	lease, err := acquireIQ(t, selector)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Credential.ID == id {
		t.Fatal("a fail inside the stale window must still be excluded")
	}
	lease.Release()
}

func TestIQGateDoesNotExcludeStaleFail(t *testing.T) {
	selector, id := newIQGateFixture(t, "stale-fail")
	selector.SetIQGate(true, 24*time.Hour)
	checked := time.Now().UTC().Add(-25 * time.Hour)
	saveIQVerdict(t, selector, id, account.IQProbe{
		AccountID: id, Verdict: account.IQVerdictFail, CheckedAt: checked,
		NextCheckAt: checked.Add(time.Hour), UpdatedAt: checked,
	})
	lease, err := acquireIQ(t, selector)
	if err != nil {
		t.Fatalf("a stale fail must fail open and still lease, got %v", err)
	}
	// The stale account carries the higher priority, so receiving it back is
	// positive proof it is routable again rather than merely not-first.
	if lease.Credential.ID != id {
		t.Fatalf("leased %d, want the previously-excluded account %d back in rotation", lease.Credential.ID, id)
	}
	lease.Release()
}

func TestIQGateAllowsUnknownExemptAndUntested(t *testing.T) {
	cases := []struct {
		name  string
		probe *account.IQProbe
	}{
		{name: "never-tested", probe: nil},
		{name: "unknown", probe: &account.IQProbe{Verdict: account.IQVerdictUnknown}},
		{name: "exempt-fail", probe: &account.IQProbe{Verdict: account.IQVerdictFail, Exempt: true}},
		{name: "zero-checked-at", probe: &account.IQProbe{Verdict: account.IQVerdictFail}},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			selector, id := newIQGateFixture(t, item.name)
			selector.SetIQGate(true, account.DefaultIQStaleAfter)
			now := time.Now().UTC()
			if item.probe != nil {
				probe := *item.probe
				probe.AccountID = id
				probe.NextCheckAt = now
				probe.UpdatedAt = now
				saveIQVerdict(t, selector, id, probe)
			}
			lease, err := acquireIQ(t, selector)
			if err != nil {
				t.Fatalf("%s must route normally, got %v", item.name, err)
			}
			lease.Release()
		})
	}
}

// When the gate is the only reason the pool is empty, it must release. This is
// the guarantee that no scan can take the pool down.
func TestIQGatePoolFloorReleasesFullyFailedPool(t *testing.T) {
	selector, ids := newIQGatePool(t, "only-fail", 0)
	id := ids[0]
	selector.SetIQGate(true, account.DefaultIQStaleAfter)
	now := time.Now().UTC()
	saveIQVerdict(t, selector, id, account.IQProbe{
		AccountID: id, Verdict: account.IQVerdictFail, CheckedAt: now, NextCheckAt: now.Add(time.Hour), UpdatedAt: now,
	})
	lease, err := acquireIQ(t, selector)
	if err != nil {
		t.Fatalf("pool floor must release an all-fail pool rather than fail the request, got %v", err)
	}
	if lease.Credential.ID != id {
		t.Fatalf("lease = %d, want %d", lease.Credential.ID, id)
	}
	lease.Release()
}

// The floor must NOT rescue a pool whose other candidates are merely cooling:
// the correct behaviour there is to wait for a healthy account, not to put a
// known-degraded one back on the wire. If this regressed, the gate would
// silently stop doing anything in normal operation.
func TestIQGatePoolFloorStaysClosedWhileHealthyAccountsCool(t *testing.T) {
	ctx := context.Background()
	database, err := relational.OpenSQLite(ctx, filepath.Join(t.TempDir(), "iq-floor.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	accounts := relational.NewAccountRepository(database)
	degraded, _, err := accounts.UpsertByIdentity(ctx, account.Credential{
		Provider: account.ProviderBuild, Name: "degraded", SourceKey: "degraded", EncryptedAccessToken: "e",
		Enabled: true, AuthStatus: account.AuthStatusActive, Priority: 200, MaxConcurrent: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Priority 10 so the selector prefers it, but it is cooling: without the
	// floor the request must fail rather than fall through to the bad account.
	cooling, _, err := accounts.UpsertByIdentity(ctx, account.Credential{
		Provider: account.ProviderBuild, Name: "cooling", SourceKey: "cooling", EncryptedAccessToken: "e",
		Enabled: true, AuthStatus: account.AuthStatusActive, Priority: 10, MaxConcurrent: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC().Add(10 * time.Minute)
	if err := accounts.UpdateHealth(ctx, cooling.ID, account.ProviderBuild, 1, &until, "upstream status 504", false); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := accounts.SaveIQProbe(ctx, account.IQProbe{
		AccountID: degraded.ID, Verdict: account.IQVerdictFail, CheckedAt: now, NextCheckAt: now.Add(time.Hour), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	selector := NewSelector(accounts, memory.NewConcurrencyLimiter(), memory.NewStickyStore(), nil, time.Hour, time.Second, time.Minute)
	selector.SetIQGate(true, account.DefaultIQStaleAfter)
	_, err = acquireIQ(t, selector)
	if err == nil {
		t.Fatal("a cooling healthy account must not be bypassed by the IQ pool floor")
	}
	var unavailable *SelectionUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("err = %v, want SelectionUnavailableError", err)
	}
	if unavailable.Reason != SelectionCooling {
		t.Fatalf("reason = %q, want %q — the floor fired while a healthy account was merely cooling",
			unavailable.Reason, SelectionCooling)
	}
}

// A verdict committed while a candidate snapshot is already cached must take
// effect without a snapshot reload. This is what the in-process overlay is for.
func TestIQGateOverlayAppliesWithoutSnapshotReload(t *testing.T) {
	selector, id := newIQGateFixture(t, "overlay")
	selector.SetIQGate(true, account.DefaultIQStaleAfter)
	// Warm the snapshot while the account is healthy.
	lease, err := acquireIQ(t, selector)
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()

	iqCheckedAt := time.Now().UTC()
	selector.ApplyInvalidation(repository.InvalidationEvent{
		Kind: repository.InvalidationAccountIQChanged, Provider: account.ProviderBuild, AccountID: id,
		IQVerdict: string(account.IQVerdictFail), IQCheckedAt: &iqCheckedAt, IQExempt: false,
	})
	lease, err = acquireIQ(t, selector)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Credential.ID == id {
		t.Fatal("overlay fail was leased; the verdict did not apply without a snapshot reload")
	}
	lease.Release()
}

// An exemption toggle carries no checked_at, and must never be readable as a
// fresh fail — otherwise releasing an account would immediately re-block it.
func TestIQGateExemptionEventDoesNotImplyFreshFail(t *testing.T) {
	selector, id := newIQGateFixture(t, "exempt-event")
	selector.SetIQGate(true, account.DefaultIQStaleAfter)
	lease, err := acquireIQ(t, selector)
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()

	selector.ApplyInvalidation(repository.InvalidationEvent{
		Kind: repository.InvalidationAccountIQChanged, Provider: account.ProviderBuild, AccountID: id,
		IQVerdict: string(account.IQVerdictFail), IQExempt: true,
	})
	lease, err = acquireIQ(t, selector)
	if err != nil {
		t.Fatalf("an exempting event must not re-block the account, got %v", err)
	}
	lease.Release()
}

func TestIQFloorAppliesOnlyWhenGateIsTheSoleReason(t *testing.T) {
	cases := []struct {
		name                                                          string
		excluded, considered, supported, modelCooling, cooling, quota int
		want                                                          bool
	}{
		{name: "sole reason", excluded: 3, considered: 3, supported: 3, want: true},
		{name: "nothing excluded", excluded: 0, considered: 3, supported: 3, want: false},
		{name: "healthy account cooling", excluded: 1, considered: 2, supported: 2, cooling: 1, want: false},
		{name: "healthy account quota exhausted", excluded: 1, considered: 2, supported: 2, quota: 1, want: false},
		{name: "model unsupported", excluded: 1, considered: 2, supported: 1, want: false},
		{name: "model cooling", excluded: 1, considered: 2, supported: 2, modelCooling: 1, want: false},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			got := iqFloorApplies(item.excluded, item.considered, item.supported, item.modelCooling, item.cooling, item.quota)
			if got != item.want {
				t.Fatalf("iqFloorApplies(%d,%d,%d,%d,%d,%d) = %v, want %v",
					item.excluded, item.considered, item.supported, item.modelCooling, item.cooling, item.quota, got, item.want)
			}
		})
	}
}

// Regression: clearIQOverrides used to return early while still holding iqMu.
// sync.Mutex is not reentrant, so the first invalidation that hit one of those
// returns wedged every later invalidation for the life of the process. A
// deadlock test cannot assert by failing fast — the only symptom is a hang — so
// it runs the calls on a goroutine with a deadline.
func TestClearIQOverridesDoesNotLeakTheLock(t *testing.T) {
	selector := NewSelector(nil, nil, nil, nil, 0, 0, 0)
	selector.iqOverrides[1] = iqOverride{provider: account.ProviderBuild, revision: 1}
	selector.iqOverrides[2] = iqOverride{provider: account.ProviderWeb, revision: 1}

	done := make(chan struct{})
	go func() {
		defer close(done)
		// All three exit paths: single account, whole provider, and everything.
		selector.clearIQOverrides(account.ProviderBuild, 1)
		selector.clearIQOverrides(account.ProviderBuild, 0)
		selector.clearIQOverrides("", 0)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("clearIQOverrides deadlocked: a return path escaped while holding iqMu")
	}
}
