package relational

import (
	"context"
	"strings"
	"time"

	"github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/repository"
	"gorm.io/gorm"
)

const (
	iqProbeModelLimit     = 255
	iqProbeAnswerTailSize = 512
	iqProbeRequestIDLimit = 64
	// iqProbeListPageSize bounds the administrator page size so one request
	// cannot ask the gateway to hydrate the whole pool.
	iqProbeListMaxPageSize = 200
)

func accountIQProbeFromModel(row accountIQProbeModel) account.IQProbe {
	return account.IQProbe{
		AccountID: row.AccountID, Verdict: account.NormalizeIQVerdict(row.Verdict), Score: row.Score,
		Attempts: row.Attempts, Model: row.Model, AnswerTail: row.AnswerTail, LastRequestID: row.LastRequestID,
		CheckedAt: row.CheckedAt.UTC(), NextCheckAt: row.NextCheckAt.UTC(), Exempt: row.Exempt, UpdatedAt: row.UpdatedAt.UTC(),
	}
}

func accountIQProbeToModel(value account.IQProbe) accountIQProbeModel {
	return accountIQProbeModel{
		AccountID: value.AccountID, Verdict: string(account.NormalizeIQVerdict(string(value.Verdict))), Score: value.Score,
		Attempts: value.Attempts, Model: truncate(strings.TrimSpace(value.Model), iqProbeModelLimit),
		AnswerTail:    truncate(value.AnswerTail, iqProbeAnswerTailSize),
		LastRequestID: truncate(strings.TrimSpace(value.LastRequestID), iqProbeRequestIDLimit),
		CheckedAt:     value.CheckedAt.UTC(), NextCheckAt: value.NextCheckAt.UTC(), Exempt: value.Exempt, UpdatedAt: value.UpdatedAt.UTC(),
	}
}

// GetIQProbe returns the stored verdict, or repository.ErrNotFound when the
// account has never been tested.
func (r *AccountRepository) GetIQProbe(ctx context.Context, accountID uint64) (account.IQProbe, error) {
	var row accountIQProbeModel
	if err := r.db.db.WithContext(ctx).First(&row, "account_id = ?", accountID).Error; err != nil {
		return account.IQProbe{}, mapError(err)
	}
	return accountIQProbeFromModel(row), nil
}

// GetIQProbes bulk-loads verdicts for a candidate set. Missing rows are simply
// absent from the map, which the selector reads as "never tested".
func (r *AccountRepository) GetIQProbes(ctx context.Context, accountIDs []uint64) (map[uint64]account.IQProbe, error) {
	result := make(map[uint64]account.IQProbe, len(accountIDs))
	if len(accountIDs) == 0 {
		return result, nil
	}
	var rows []accountIQProbeModel
	if err := r.db.db.WithContext(ctx).Where("account_id IN ?", accountIDs).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		result[row.AccountID] = accountIQProbeFromModel(row)
	}
	return result, nil
}

// SaveIQProbe persists a verdict and publishes it so the running selector picks
// it up on the next request without waiting for a snapshot reload.
func (r *AccountRepository) SaveIQProbe(ctx context.Context, value account.IQProbe) error {
	row := accountIQProbeToModel(value)
	if err := r.db.db.WithContext(ctx).Save(&row).Error; err != nil {
		return err
	}
	r.notifyInvalidation(ctx, repository.InvalidationEvent{
		Kind: repository.InvalidationAccountIQChanged, Provider: account.ProviderBuild, AccountID: value.AccountID,
		IQVerdict: string(account.NormalizeIQVerdict(string(value.Verdict))), IQCheckedAt: &value.CheckedAt, IQExempt: value.Exempt,
	})
	return nil
}

// SetIQExempt toggles the manual override without touching the verdict, so an
// administrator can release an account immediately and still see why it failed.
func (r *AccountRepository) SetIQExempt(ctx context.Context, accountID uint64, exempt bool, now time.Time) error {
	if err := r.db.db.WithContext(ctx).Model(&accountIQProbeModel{}).
		Where("account_id = ?", accountID).
		Updates(map[string]any{"exempt": exempt, "updated_at": now.UTC()}).Error; err != nil {
		return err
	}
	r.notifyInvalidation(ctx, repository.InvalidationEvent{
		Kind: repository.InvalidationAccountIQChanged, Provider: account.ProviderBuild, AccountID: accountID,
		IQExempt: exempt, IQCheckedAt: &now,
	})
	return nil
}

// ListDueIQProbeTargets returns Build accounts due for a re-probe, together with
// the egress node each probe must be pinned to. Accounts with no verdict row at
// all are included, so a freshly added account is tested once rather than never.
func (r *AccountRepository) ListDueIQProbeTargets(ctx context.Context, now time.Time, limit int) ([]repository.IQProbeTarget, error) {
	if limit <= 0 {
		limit = 50
	}
	type row struct {
		AccountID    uint64
		EgressNodeID *uint64
	}
	var rows []row
	err := r.db.db.WithContext(ctx).Model(&accountModel{}).
		Select("provider_accounts.id AS account_id, provider_accounts.egress_node_id AS egress_node_id").
		Joins("LEFT JOIN account_iq_probes AS iq ON iq.account_id = provider_accounts.id").
		Where("provider_accounts.provider = ? AND provider_accounts.enabled = ? AND provider_accounts.auth_status = ? AND (iq.account_id IS NULL OR (iq.exempt = ? AND iq.next_check_at <= ?))",
			account.ProviderBuild, true, account.AuthStatusActive, false, now.UTC()).
		Order("provider_accounts.id ASC").Limit(limit).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	targets := make([]repository.IQProbeTarget, 0, len(rows))
	for _, item := range rows {
		target := repository.IQProbeTarget{AccountID: item.AccountID}
		if item.EgressNodeID != nil {
			target.EgressNodeID = *item.EgressNodeID
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// GetIQProbeTarget resolves one account's probe target regardless of its
// schedule, so the panel's manual re-probe and the periodic scan agree on which
// egress node the probe must be pinned to.
func (r *AccountRepository) GetIQProbeTarget(ctx context.Context, accountID uint64) (repository.IQProbeTarget, error) {
	var row struct {
		EgressNodeID *uint64
	}
	err := r.db.db.WithContext(ctx).Model(&accountModel{}).
		Select("egress_node_id").
		Where("id = ? AND provider = ?", accountID, account.ProviderBuild).
		Take(&row).Error
	if err != nil {
		return repository.IQProbeTarget{}, mapError(err)
	}
	target := repository.IQProbeTarget{AccountID: accountID}
	if row.EgressNodeID != nil {
		target.EgressNodeID = *row.EgressNodeID
	}
	return target, nil
}

// IQProbeListFilter/IQProbeView/IQProbeSummary 定义在 repository 包（见 repository/iq.go），
// 这里只负责把领域结论与账号身份装配成面板行。
// ListIQProbePage returns Build accounts joined with their verdict. Accounts
// that have never been tested are included with an unknown verdict so the panel
// shows the whole pool, not only the tested part.
func (r *AccountRepository) ListIQProbePage(ctx context.Context, filter repository.IQProbeListFilter, page, pageSize int) ([]repository.IQProbeView, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > iqProbeListMaxPageSize {
		pageSize = iqProbeListMaxPageSize
	}
	query := r.db.db.WithContext(ctx).Table("provider_accounts AS account").
		Joins("LEFT JOIN account_iq_probes AS iq ON iq.account_id = account.id").
		Where("account.provider = ?", account.ProviderBuild)
	if verdict := account.NormalizeIQVerdict(filter.Verdict); verdict != "" && filter.Verdict != "" {
		// Rows with no verdict row at all are "never tested"; fold them into
		// unknown so the filter matches what the panel displays.
		raw := strings.TrimSpace(filter.Verdict)
		if raw == string(account.IQVerdictUnknown) {
			query = query.Where("(iq.account_id IS NULL OR iq.verdict = ?)", string(account.IQVerdictUnknown))
		} else {
			query = query.Where("iq.verdict = ?", raw)
		}
	}
	if filter.Exempt != nil {
		if *filter.Exempt {
			query = query.Where("iq.exempt = ?", true)
		} else {
			query = query.Where("(iq.exempt IS NULL OR iq.exempt = ?)", false)
		}
	}
	if search := strings.TrimSpace(filter.Search); search != "" {
		pattern := "%" + strings.ToLower(search) + "%"
		query = query.Where("LOWER(account.name) LIKE ? OR LOWER(COALESCE(account.email, '')) LIKE ?", pattern, pattern)
	}
	var total int64
	if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	// The joined columns are aliased flat rather than selected as iq.* into a
	// nested model: GORM treats a struct-pointer field as a relation and rejects
	// it ("define a valid foreign key for relations"), and iq.* would also
	// collide with the account_id projected from the account side.
	type row struct {
		AccountID     uint64
		Name          string
		Email         *string
		Enabled       bool
		AuthStatus    string
		IQVerdict     *string
		IQScore       *float64
		IQAttempts    *int
		IQModel       *string
		IQAnswerTail  *string
		IQLastRequest *string
		IQCheckedAt   *time.Time
		IQNextCheckAt *time.Time
		IQExemptFlag  *bool
		IQUpdatedAt   *time.Time
	}
	var rows []row
	now := filter.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	err := query.Session(&gorm.Session{}).
		Select(`account.id AS account_id, account.name AS name, account.email AS email,
			account.enabled AS enabled, account.auth_status AS auth_status,
			iq.verdict AS iq_verdict, iq.score AS iq_score, iq.attempts AS iq_attempts,
			iq.model AS iq_model, iq.answer_tail AS iq_answer_tail,
			iq.last_request_id AS iq_last_request, iq.checked_at AS iq_checked_at,
			iq.next_check_at AS iq_next_check_at, iq.exempt AS iq_exempt_flag,
			iq.updated_at AS iq_updated_at`).
		Order("account.id ASC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&rows).Error
	if err != nil {
		return nil, 0, err
	}
	views := make([]repository.IQProbeView, 0, len(rows))
	for _, item := range rows {
		view := repository.IQProbeView{AccountID: item.AccountID, Name: item.Name, Enabled: item.Enabled, AuthStatus: item.AuthStatus}
		if item.Email != nil {
			view.Email = *item.Email
		}
		// A nil verdict column means the LEFT JOIN found no probe row at all,
		// i.e. the account has never been tested. That is reported as unknown,
		// which routes normally.
		if item.IQVerdict != nil {
			probe := account.IQProbe{AccountID: item.AccountID, Verdict: account.NormalizeIQVerdict(*item.IQVerdict)}
			if item.IQScore != nil {
				probe.Score = *item.IQScore
			}
			if item.IQAttempts != nil {
				probe.Attempts = *item.IQAttempts
			}
			if item.IQModel != nil {
				probe.Model = *item.IQModel
			}
			if item.IQAnswerTail != nil {
				probe.AnswerTail = *item.IQAnswerTail
			}
			if item.IQLastRequest != nil {
				probe.LastRequestID = *item.IQLastRequest
			}
			if item.IQCheckedAt != nil {
				probe.CheckedAt = item.IQCheckedAt.UTC()
			}
			if item.IQNextCheckAt != nil {
				probe.NextCheckAt = item.IQNextCheckAt.UTC()
			}
			if item.IQExemptFlag != nil {
				probe.Exempt = *item.IQExemptFlag
			}
			if item.IQUpdatedAt != nil {
				probe.UpdatedAt = item.IQUpdatedAt.UTC()
			}
			view.Probe = probe
			view.Blocking = probe.Excludes(now, filter.StaleAfter)
		} else {
			view.Probe = account.IQProbe{AccountID: item.AccountID, Verdict: account.IQVerdictUnknown}
		}
		views = append(views, view)
	}
	return views, total, nil
}

// IQProbeSummary is defined in the repository package (see repository/iq.go).
// SummarizeIQProbes counts verdicts across the whole Build pool. Blocking uses
// the same fail-open rule as the selector, so the counter answers "how many
// accounts is the gate actually holding out right now".
func (r *AccountRepository) SummarizeIQProbes(ctx context.Context, staleAfter time.Duration) (repository.IQProbeSummary, error) {
	var rows []accountIQProbeModel
	if err := r.db.db.WithContext(ctx).Table("account_iq_probes AS iq").
		Joins("JOIN provider_accounts AS account ON account.id = iq.account_id").
		Where("account.provider = ? AND account.enabled = ? AND account.auth_status = ?", account.ProviderBuild, true, account.AuthStatusActive).
		Find(&rows).Error; err != nil {
		return repository.IQProbeSummary{}, err
	}
	now := time.Now().UTC()
	var summary repository.IQProbeSummary
	if err := r.db.db.WithContext(ctx).Table("provider_accounts AS account").
		Where("account.provider = ? AND account.enabled = ? AND account.auth_status = ?", account.ProviderBuild, true, account.AuthStatusActive).
		Count(&summary.Total).Error; err != nil {
		return repository.IQProbeSummary{}, err
	}
	for _, row := range rows {
		probe := accountIQProbeFromModel(row)
		switch probe.Verdict {
		case account.IQVerdictPass:
			summary.Pass++
		case account.IQVerdictFail:
			summary.Fail++
		default:
			summary.Unknown++
		}
		if probe.Exempt {
			summary.Exempt++
		}
		if probe.Excludes(now, staleAfter) {
			summary.Blocking++
		}
	}
	return summary, nil
}

// getRoutingIQProbes loads the verdicts of the routable Build accounts once per
// provider load, so a cold process start already routes correctly without the
// in-process overlay.
func (r *AccountRepository) getRoutingIQProbes(ctx context.Context, provider account.Provider) (map[uint64]account.IQProbe, error) {
	var rows []accountIQProbeModel
	if err := r.db.db.WithContext(ctx).Table("account_iq_probes AS iq").
		Select("iq.*").
		Joins("JOIN provider_accounts AS account ON account.id = iq.account_id").
		Where("account.provider = ? AND account.enabled = ? AND account.auth_status = ?", provider, true, account.AuthStatusActive).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[uint64]account.IQProbe, len(rows))
	for _, row := range rows {
		result[row.AccountID] = accountIQProbeFromModel(row)
	}
	return result, nil
}
