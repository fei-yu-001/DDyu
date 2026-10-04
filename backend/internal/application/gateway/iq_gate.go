package gateway

import (
	"time"

	accountdomain "github.com/chenyme/grok2api/backend/internal/domain/account"
	"github.com/chenyme/grok2api/backend/internal/repository"
)

// IQ 门槛（"智商检测"）在选号阶段生效。这里刻意与 applyBuildBotFlaggedFilter
// 采取相反的做法：那个过滤器在建快照之前生效，所以开关一变就得清缓存；而本门槛
// 的事实是「每个账号各自的结论」，既没有开关需要翻转、也不需要烘焙进任何快照，
// 因此 SetIQGate 不会清缓存，新结论在下一个请求即刻生效。
//
// 两条独立的 fail-open 保证：
//  1. 只有「新鲜的、未豁免的 fail」才排除账号（见 account.IQProbe.Excludes）；
//     unknown、过期、从未检测、人工豁免一律照常路由。
//  2. 池保护下限：若门槛会把整个 provider 池清空，则放行被门槛拦下的账号。
//     任何一次扫描都不可能把号池打挂。

// iqOverride 是运行期叠加的账号结论，来源是失效事件总线。DB 行是权威来源，
// 叠加层只是把「DB 已提交但候选快照尚未刷新」这段窗口压到亚秒级。
type iqOverride struct {
	provider  accountdomain.Provider
	probe     accountdomain.IQProbe
	revision  uint64
	expiresAt time.Time
}

// SetIQGate 开关 IQ 门槛。它不会清空候选快照缓存——门槛不在快照里，翻转开关
// 必须在下一个请求就生效，而清缓存会把这个「零成本」变成一次全池重建。
func (s *Selector) SetIQGate(enabled bool, staleAfter time.Duration) {
	if staleAfter <= 0 {
		staleAfter = accountdomain.DefaultIQStaleAfter
	}
	s.configMu.Lock()
	s.iqGateEnabled = enabled
	s.iqStaleAfter = staleAfter
	s.configMu.Unlock()
}

func (s *Selector) iqGate() (bool, time.Duration) {
	if s == nil {
		return false, accountdomain.DefaultIQStaleAfter
	}
	s.configMu.RLock()
	enabled, staleAfter := s.iqGateEnabled, s.iqStaleAfter
	s.configMu.RUnlock()
	if staleAfter <= 0 {
		staleAfter = accountdomain.DefaultIQStaleAfter
	}
	return enabled, staleAfter
}

// applyIQInvalidation 把一个账号的新结论写进运行期叠加层。修订号与 updatedAt
// 的单调性保护和 applyHealthInvalidation 同源：跨实例乱序到达的旧事件必须被丢弃，
// 否则一次 pass 可能被随后迟到的 fail 覆盖。
func (s *Selector) applyIQInvalidation(event repository.InvalidationEvent) {
	updatedAt := event.PublishedAt.UTC()
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	probe := accountdomain.IQProbe{
		AccountID: event.AccountID,
		Verdict:   accountdomain.NormalizeIQVerdict(event.IQVerdict),
		Exempt:    event.IQExempt,
		UpdatedAt: updatedAt,
	}
	if event.IQCheckedAt != nil {
		probe.CheckedAt = event.IQCheckedAt.UTC()
	}
	// 未携带 checked_at 的事件（例如人工豁免切换）不应把结论判成「刚刚检测过」，
	// 否则一次豁免解除就会被当成一次新鲜 fail。
	if probe.Verdict == accountdomain.IQVerdictFail && probe.CheckedAt.IsZero() {
		return
	}
	value := iqOverride{
		provider: event.Provider, probe: probe, revision: event.Revision,
		expiresAt: updatedAt.Add(routingHealthOverrideTTL),
	}
	if !time.Now().UTC().Before(value.expiresAt) {
		return
	}
	s.iqMu.Lock()
	current, exists := s.iqOverrides[event.AccountID]
	if exists {
		if current.revision > 0 && value.revision > 0 && value.revision < current.revision {
			s.iqMu.Unlock()
			return
		}
		if (current.revision == 0 || value.revision == 0) && value.probe.UpdatedAt.Before(current.probe.UpdatedAt) {
			s.iqMu.Unlock()
			return
		}
	}
	s.iqOverrides[event.AccountID] = value
	s.iqMu.Unlock()
}

func (s *Selector) clearIQOverrides(provider accountdomain.Provider, accountID uint64) {
	// The defer is load-bearing: the early returns below must not escape with
	// the lock held, and sync.Mutex is not reentrant — leaking it here wedges
	// every later invalidation for the life of the process.
	s.iqMu.Lock()
	defer s.iqMu.Unlock()
	if accountID != 0 {
		delete(s.iqOverrides, accountID)
		return
	}
	if provider == "" {
		clear(s.iqOverrides)
		return
	}
	for id, value := range s.iqOverrides {
		if value.provider == provider {
			delete(s.iqOverrides, id)
		}
	}
}

// effectiveIQProbe 合并 DB 行与运行期叠加层，返回该账号当前生效的结论以及它是否
// 正在被门槛拦下。DB 行先写、叠加层后发，所以两者不可能出现「叠加层比 DB 行旧」
// 的情况；仍然显式比较 updatedAt，这样跨实例的乱序事件不会回退结论。
func (s *Selector) effectiveIQProbe(candidate accountdomain.RoutingCandidate, now time.Time) (accountdomain.IQProbe, bool) {
	enabled, staleAfter := s.iqGate()
	if !enabled {
		return accountdomain.IQProbe{}, false
	}
	row := candidate.IQProbe
	s.iqMu.RLock()
	override, hasOverride := s.iqOverrides[candidate.Credential.ID]
	if hasOverride && !now.Before(override.expiresAt) {
		hasOverride = false
	}
	s.iqMu.RUnlock()
	if hasOverride && (row == nil || !row.UpdatedAt.After(override.probe.UpdatedAt)) {
		return override.probe, override.probe.Excludes(now, staleAfter)
	}
	if row == nil {
		return accountdomain.IQProbe{}, false
	}
	return *row, row.Excludes(now, staleAfter)
}

// iqGateExcluded 报告该候选是否因 IQ 门槛被排除。门槛检查被放在过滤链的**最后**，
// 这样被它拦下的下标已经通过了全部其它可用性判断——池保护下限可以直接把它们放回
// 候选集而无需重跑整条链，也就不会把一个正在冷却或额度耗尽的账号放上线。
func (s *Selector) iqGateExcluded(candidate accountdomain.RoutingCandidate, now time.Time) bool {
	_, excluded := s.effectiveIQProbe(candidate, now)
	return excluded
}

// iqFloorApplies 报告池保护下限是否应当介入：只有当**每一个**通过其它可用性判断
// 的候选都被门槛拦下、且没有任何候选是因为冷却/额度/模型不支持被过滤时，才放行。
// 若同时存在「只是正在冷却」的健康账号，正确做法是等它恢复，而不是改用一个已判定
// 降智的账号——那会让门槛在正常情况下悄悄失效。
//
// 介入时请求仍然成功，因此不存在「因 IQ 而选号失败」的响应码：这是刻意的。
// 任何一次扫描都不可能把号池打挂，代价是全池降智时退化为「带警告地继续服务」。
func iqFloorApplies(iqExcluded, considered, supported, modelCooling, cooling, quota int) bool {
	return iqExcluded > 0 && considered == supported && modelCooling == 0 && cooling == 0 && quota == 0
}

// logIQFloorRescued 记录池保护下限的介入。全池被门槛拦下时每个请求都会走到这里，
// 因此按 candidateCacheStaleLogInterval 的既有节流口径限频，否则运维日志会被刷爆。
func (s *Selector) logIQFloorRescued(provider accountdomain.Provider, count int) {
	if s == nil || s.logger == nil {
		return
	}
	key := "iq_floor:" + string(provider)
	s.staleLogMu.Lock()
	last, seen := s.staleFallbackLoggedAt[key]
	now := time.Now().UTC()
	if seen && now.Sub(last) < candidateCacheStaleLogInterval {
		s.staleLogMu.Unlock()
		return
	}
	s.staleFallbackLoggedAt[key] = now
	s.staleLogMu.Unlock()
	s.logger.Warn("iq_gate_pool_floor_rescued", "provider", provider, "excluded_accounts", count)
}

// dropIQExcludedFromIndexes 从额度探测候选里剔除被门槛拦下的账号。额度探测分支
// 在过滤链中先于 IQ 检查入队，不在这里剔除就会绕过门槛。
func dropIQExcludedFromIndexes(s *Selector, values []accountdomain.RoutingCandidate, indexes []int, now time.Time) []int {
	if len(indexes) == 0 {
		return indexes
	}
	if enabled, _ := s.iqGate(); !enabled {
		return indexes
	}
	kept := make([]int, 0, len(indexes))
	for _, index := range indexes {
		if index < 0 || index >= len(values) {
			continue
		}
		if s.iqGateExcluded(values[index], now) {
			continue
		}
		kept = append(kept, index)
	}
	return kept
}
