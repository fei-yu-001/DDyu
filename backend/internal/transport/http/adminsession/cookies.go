package adminsession

const (
	AccessCookieName  = "grok2api_admin_access"
	RefreshCookieName = "grok2api_admin_refresh"

	// PageSession 携带与 access 相同的 JWT，但 path 为 /，供 HTML 页面门禁
	// （如 /story/ 日记页）在浏览器整页请求时读取；API cookie 保持 /api/admin/v1 收敛不变。
	PageSessionCookieName = "grok2api_admin_page_session"

	AccessCookiePath = "/api/admin/v1"
	// Refresh cookie 的 path 必须是 /：/story/ 等整页门禁在 access JWT 过期后
	// 需要用它自续期，否则刷新日记页会被弹去登录页。
	// httpOnly + SameSite=Strict 不变，仍只发给同源服务器。
	RefreshCookiePath     = "/"
	PageSessionCookiePath = "/"
)
