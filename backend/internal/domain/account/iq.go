package account

import "time"

// IQVerdict is the outcome of the reasoning-puzzle ("智商检测") probe for one
// account. The verdict is deliberately tri-state: only unanimous evidence acts,
// a mixed result stays unknown and therefore excludes nothing.
type IQVerdict string

const (
	// IQVerdictPass means every attempt answered the puzzle correctly.
	IQVerdictPass IQVerdict = "pass"
	// IQVerdictFail means no attempt answered the puzzle correctly. This is the
	// only verdict that can remove an account from automatic routing.
	IQVerdictFail IQVerdict = "fail"
	// IQVerdictUnknown covers a mixed result, a probe that never reached the
	// model, and an account that has never been tested. It is always routable.
	IQVerdictUnknown IQVerdict = "unknown"
)

// NormalizeIQVerdict maps arbitrary stored text onto the three known verdicts.
// Anything unrecognized degrades to unknown so a corrupt row can never exclude
// an account.
func NormalizeIQVerdict(value string) IQVerdict {
	switch IQVerdict(value) {
	case IQVerdictPass:
		return IQVerdictPass
	case IQVerdictFail:
		return IQVerdictFail
	default:
		return IQVerdictUnknown
	}
}

const (
	// DefaultIQStaleAfter is how long a fail verdict stays actionable. Beyond it
	// the verdict is treated as unknown: a month-old puzzle result must not keep
	// an account out of rotation forever.
	DefaultIQStaleAfter = 72 * time.Hour
	// DefaultIQCheckInterval is the spacing between scheduled re-probes.
	DefaultIQCheckInterval = 6 * time.Hour
	// DefaultIQRetryInterval re-probes sooner after a failed or unknown run, so
	// a genuinely degraded account can earn its way back quickly.
	DefaultIQRetryInterval = 1 * time.Hour
)

// IQProbe is the persisted per-account IQ result plus the evidence an
// administrator needs to audit a wrong judgement.
type IQProbe struct {
	AccountID uint64
	Verdict   IQVerdict
	// Score is the fraction of attempts that matched (1, 0.5, or 0 for the
	// two-attempt rule), kept for display only — Excludes is authoritative.
	Score float64
	// Attempts is how many probe requests actually completed.
	Attempts int
	// Model is the Build model that was probed, so a verdict is never read as
	// a property of the account when the model behind it has changed.
	Model string
	// AnswerTail is the last visible line of the final attempt, truncated by
	// the probe. Evidence for humans; never used for grading.
	AnswerTail string
	// LastRequestID ties the verdict back to the request audit trail.
	LastRequestID string
	CheckedAt     time.Time
	// NextCheckAt drives the periodic due-scan query.
	NextCheckAt time.Time
	// Exempt is the per-account manual override. An exempt account is always
	// routable regardless of verdict.
	Exempt    bool
	UpdatedAt time.Time
}

// Excludes is the single fail-open rule for the IQ gate, called from the
// selector hot path and the admin list so the rule cannot drift between them.
// Only a fresh, un-exempt fail verdict removes an account from automatic
// routing. Unknown verdicts, stale verdicts, never-tested accounts and
// manually exempted accounts are all always routable.
func (p IQProbe) Excludes(now time.Time, staleAfter time.Duration) bool {
	if p.Exempt || p.Verdict != IQVerdictFail {
		return false
	}
	if staleAfter <= 0 {
		staleAfter = DefaultIQStaleAfter
	}
	checked := p.CheckedAt.UTC()
	if checked.IsZero() {
		return false
	}
	return now.UTC().Sub(checked) < staleAfter
}
