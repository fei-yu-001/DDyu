package relational

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/repository"
)

func newIQTestRepo(t *testing.T) (*AccountRepository, context.Context) {
	t.Helper()
	ctx := context.Background()
	database, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "account-iq.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.InitializeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	return NewAccountRepository(database), ctx
}

func createIQAccount(t *testing.T, ctx context.Context, repo *AccountRepository, name string) uint64 {
	t.Helper()
	created, _, err := repo.UpsertByIdentity(ctx, account.Credential{
		Provider: account.ProviderBuild, Name: name, SourceKey: name,
		EncryptedAccessToken: "encrypted", Enabled: true,
		AuthStatus: account.AuthStatusActive, Priority: 10, MaxConcurrent: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return created.ID
}

// Timestamps must survive the round trip in UTC. A verdict's freshness is decided
// by comparing CheckedAt against the stale window, so a local-time round trip
// would silently shift every verdict by the machine's offset.
func TestIQProbeRoundTripPreservesVerdictAndUTC(t *testing.T) {
	repo, ctx := newIQTestRepo(t)
	id := createIQAccount(t, ctx, repo, "iq-round-trip")
	checked := time.Date(2026, 10, 1, 8, 30, 0, 0, time.UTC)
	want := account.IQProbe{
		AccountID: id, Verdict: account.IQVerdictFail, Score: 0.5, Attempts: 2,
		Model: "grok-4.7", AnswerTail: "答案：36", LastRequestID: "req-1",
		CheckedAt: checked, NextCheckAt: checked.Add(time.Hour), Exempt: true,
		UpdatedAt: checked,
	}
	if err := repo.SaveIQProbe(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := repo.GetIQProbe(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Verdict != want.Verdict || got.Score != want.Score || got.Attempts != want.Attempts {
		t.Fatalf("grading fields = %+v, want %+v", got, want)
	}
	if !got.Exempt {
		t.Fatal("Exempt = false after a round trip that set it")
	}
	if !got.CheckedAt.Equal(checked) {
		t.Fatalf("CheckedAt = %v, want %v", got.CheckedAt.UTC(), checked)
	}
	if got.CheckedAt.Location() != time.UTC {
		t.Fatalf("CheckedAt location = %v, want UTC", got.CheckedAt.Location())
	}
	if got.AnswerTail != want.AnswerTail || got.LastRequestID != want.LastRequestID {
		t.Fatalf("evidence = (%q,%q), want (%q,%q)", got.AnswerTail, got.LastRequestID, want.AnswerTail, want.LastRequestID)
	}
}

func TestGetIQProbeMissingReturnsNotFound(t *testing.T) {
	repo, ctx := newIQTestRepo(t)
	id := createIQAccount(t, ctx, repo, "iq-missing")
	if _, err := repo.GetIQProbe(ctx, id); err == nil {
		t.Fatal("GetIQProbe succeeded for an account that was never probed")
	}
}

// Never-tested accounts must be picked up by the due scan, or a fresh pool would
// never get its first verdict and the gate would sit inert forever.
func TestListDueIQProbeTargetsIncludesNeverTested(t *testing.T) {
	repo, ctx := newIQTestRepo(t)
	fresh := createIQAccount(t, ctx, repo, "iq-due-fresh")
	notDue := createIQAccount(t, ctx, repo, "iq-due-not-yet")
	now := time.Now().UTC()
	if err := repo.SaveIQProbe(ctx, account.IQProbe{
		AccountID: notDue, Verdict: account.IQVerdictPass,
		CheckedAt: now, NextCheckAt: now.Add(6 * time.Hour), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	targets, err := repo.ListDueIQProbeTargets(ctx, now, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].AccountID != fresh {
		t.Fatalf("targets = %+v, want only the never-tested account %d", targets, fresh)
	}
}

// The panel's manual re-probe and the periodic scan must agree on which node an
// account is probed through, so the lookup cannot be filtered by schedule.
func TestGetIQProbeTargetIgnoresSchedule(t *testing.T) {
	repo, ctx := newIQTestRepo(t)
	id := createIQAccount(t, ctx, repo, "iq-target")
	now := time.Now().UTC()
	if err := repo.SaveIQProbe(ctx, account.IQProbe{
		AccountID: id, Verdict: account.IQVerdictPass,
		CheckedAt: now, NextCheckAt: now.Add(6 * time.Hour), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	target, err := repo.GetIQProbeTarget(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if target.AccountID != id {
		t.Fatalf("AccountID = %d, want %d", target.AccountID, id)
	}
}

// The panel must show never-tested accounts as unknown rather than dropping them,
// otherwise the list silently shows a fraction of the pool.
func TestListIQProbePageIncludesNeverTestedAsUnknown(t *testing.T) {
	repo, ctx := newIQTestRepo(t)
	probed := createIQAccount(t, ctx, repo, "iq-page-probed")
	untested := createIQAccount(t, ctx, repo, "iq-page-untested")
	now := time.Now().UTC()
	if err := repo.SaveIQProbe(ctx, account.IQProbe{
		AccountID: probed, Verdict: account.IQVerdictFail,
		CheckedAt: now, NextCheckAt: now.Add(time.Hour), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	views, total, err := repo.ListIQProbePage(ctx, repository.IQProbeListFilter{Now: now, StaleAfter: 72 * time.Hour}, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(views) != 2 {
		t.Fatalf("total/views = %d/%d, want 2/2", total, len(views))
	}
	byID := map[uint64]repository.IQProbeView{}
	for _, view := range views {
		byID[view.AccountID] = view
	}
	if got := byID[untested]; got.Probe.Verdict != account.IQVerdictUnknown || got.Blocking {
		t.Fatalf("never-tested account = verdict %q blocking %v, want unknown/false", got.Probe.Verdict, got.Blocking)
	}
	if got := byID[probed]; got.Probe.Verdict != account.IQVerdictFail || !got.Blocking {
		t.Fatalf("fresh fail account = verdict %q blocking %v, want fail/true", got.Probe.Verdict, got.Blocking)
	}
}

// Blocking must agree with the selector's rule in every state, or the panel
// would show "0 blocked" while routing was in fact excluding accounts.
func TestListIQProbePageBlockingMatchesExcludes(t *testing.T) {
	repo, ctx := newIQTestRepo(t)
	now := time.Now().UTC()
	staleAfter := 24 * time.Hour
	cases := []struct {
		name  string
		probe *account.IQProbe
	}{
		{name: "fresh-fail", probe: &account.IQProbe{Verdict: account.IQVerdictFail, CheckedAt: now}},
		{name: "stale-fail", probe: &account.IQProbe{Verdict: account.IQVerdictFail, CheckedAt: now.Add(-25 * time.Hour)}},
		{name: "exempt-fail", probe: &account.IQProbe{Verdict: account.IQVerdictFail, CheckedAt: now, Exempt: true}},
		{name: "unknown", probe: &account.IQProbe{Verdict: account.IQVerdictUnknown, CheckedAt: now}},
		{name: "pass", probe: &account.IQProbe{Verdict: account.IQVerdictPass, CheckedAt: now}},
		{name: "never-tested", probe: nil},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			id := createIQAccount(t, ctx, repo, "iq-blocking-"+item.name)
			if item.probe != nil {
				probe := *item.probe
				probe.AccountID, probe.NextCheckAt, probe.UpdatedAt = id, now, now
				if err := repo.SaveIQProbe(ctx, probe); err != nil {
					t.Fatal(err)
				}
			}
			views, _, err := repo.ListIQProbePage(ctx, repository.IQProbeListFilter{Now: now, StaleAfter: staleAfter}, 1, 50)
			if err != nil {
				t.Fatal(err)
			}
			var got repository.IQProbeView
			for _, view := range views {
				if view.AccountID == id {
					got = view
				}
			}
			if got.Blocking != got.Probe.Excludes(now, staleAfter) {
				t.Fatalf("Blocking = %v but Excludes = %v", got.Blocking, got.Probe.Excludes(now, staleAfter))
			}
		})
	}
}

// The summary counter and the list are two views of one question ("how many
// accounts is the gate holding out"), so they must not disagree.
func TestSummarizeIQProbesAgreesWithList(t *testing.T) {
	repo, ctx := newIQTestRepo(t)
	now := time.Now().UTC()
	staleAfter := 72 * time.Hour
	for i, verdict := range []account.IQVerdict{account.IQVerdictPass, account.IQVerdictPass, account.IQVerdictFail} {
		id := createIQAccount(t, ctx, repo, "iq-summary-"+string(rune('a'+i)))
		if err := repo.SaveIQProbe(ctx, account.IQProbe{
			AccountID: id, Verdict: verdict, CheckedAt: now, NextCheckAt: now.Add(time.Hour), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	untested := createIQAccount(t, ctx, repo, "iq-summary-untested")
	summary, err := repo.SummarizeIQProbes(ctx, staleAfter)
	if err != nil {
		t.Fatal(err)
	}
	views, _, err := repo.ListIQProbePage(ctx, repository.IQProbeListFilter{Now: now, StaleAfter: staleAfter}, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	var listPass, listBlocking int64
	for _, view := range views {
		if view.Probe.Verdict == account.IQVerdictPass {
			listPass++
		}
		if view.Blocking {
			listBlocking++
		}
	}
	if summary.Total != int64(len(views)) {
		t.Fatalf("summary.Total = %d, list = %d", summary.Total, len(views))
	}
	if summary.Pass != listPass {
		t.Fatalf("summary.Pass = %d, list = %d", summary.Pass, listPass)
	}
	if summary.Blocking != listBlocking {
		t.Fatalf("summary.Blocking = %d, list = %d", summary.Blocking, listBlocking)
	}
	// The never-tested account must be counted in the total, not dropped.
	if summary.Total != 4 {
		t.Fatalf("summary.Total = %d, want 4 (three probed plus the untested one)", summary.Total)
	}
	_ = untested
}

func TestSetIQExemptTogglesWithoutTouchingVerdict(t *testing.T) {
	repo, ctx := newIQTestRepo(t)
	id := createIQAccount(t, ctx, repo, "iq-exempt")
	now := time.Now().UTC()
	if err := repo.SaveIQProbe(ctx, account.IQProbe{
		AccountID: id, Verdict: account.IQVerdictFail, Score: 0.5, Attempts: 2,
		CheckedAt: now, NextCheckAt: now.Add(time.Hour), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetIQExempt(ctx, id, true, now); err != nil {
		t.Fatal(err)
	}
	got, err := repo.GetIQProbe(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Exempt {
		t.Fatal("Exempt = false after SetIQExempt(true)")
	}
	if got.Verdict != account.IQVerdictFail {
		t.Fatal("SetIQExempt changed the verdict — it must only toggle the override")
	}
	if got.Excludes(now, 72*time.Hour) {
		t.Fatal("an exempted fail still excludes the account")
	}
	if err := repo.SetIQExempt(ctx, id, false, now); err != nil {
		t.Fatal(err)
	}
	got, err = repo.GetIQProbe(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Exempt {
		t.Fatal("Exempt = true after SetIQExempt(false)")
	}
	if !got.Excludes(now, 72*time.Hour) {
		t.Fatal("re-lifting the exemption did not restore the block")
	}
}
