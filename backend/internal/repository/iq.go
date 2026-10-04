package repository

import (
	"context"
	"time"

	"github.com/chenyme/grok2api/backend/internal/domain/account"
)

// IQRepository 是智商检测的持久化边界。刻意独立于 AccountRepository：选号热路径
// 通过 RoutingCandidate 读取结论，不会因为这里新增方法而把所有测试桩都撑破。
type IQRepository interface {
	GetIQProbe(ctx context.Context, accountID uint64) (account.IQProbe, error)
	SaveIQProbe(ctx context.Context, value account.IQProbe) error
	SetIQExempt(ctx context.Context, accountID uint64, exempt bool, now time.Time) error
	ListDueIQProbeTargets(ctx context.Context, now time.Time, limit int) ([]IQProbeTarget, error)
	GetIQProbeTarget(ctx context.Context, accountID uint64) (IQProbeTarget, error)
	ListIQProbePage(ctx context.Context, filter IQProbeListFilter, page, pageSize int) ([]IQProbeView, int64, error)
	SummarizeIQProbes(ctx context.Context, staleAfter time.Duration) (IQProbeSummary, error)
}

// IQProbeTarget 是一个到期待重测的账号，以及探测必须钉在哪个出口节点上。
//
// EgressNodeID 为 0 表示账号没有具体绑定；此时调用方必须提供一个兜底节点，否则
// 定向探测无法定位出口（见 gateway Service.CreateChatCompletion 的 ForcedEgressNodeID
// 分支：账号定向探测要求节点非零）。
type IQProbeTarget struct {
	AccountID    uint64
	EgressNodeID uint64
}

// IQProbeListFilter 收窄管理员结论列表。
type IQProbeListFilter struct {
	Verdict string
	Exempt  *bool
	Search  string
	Now     time.Time
	// StaleAfter 应用的是与选号器完全相同的 fail-open 规则，因此面板的「拦截中」
	// 这一列永远不会和路由实际行为不一致。
	StaleAfter time.Duration
}

// IQProbeView 是面板的一行：结论加上人类需要据此行动的账号身份字段。
type IQProbeView struct {
	AccountID  uint64
	Name       string
	Email      string
	Enabled    bool
	AuthStatus string
	Probe      account.IQProbe
	// Blocking 表示该结论当前正在把账号挡在自动路由之外。
	Blocking bool
}

// IQProbeSummary 是面板顶部的计数。
type IQProbeSummary struct {
	Total    int64 `json:"total"`
	Pass     int64 `json:"pass"`
	Fail     int64 `json:"fail"`
	Unknown  int64 `json:"unknown"`
	Exempt   int64 `json:"exempt"`
	Blocking int64 `json:"blocking"`
}
