# DDyu 个人站

把开源网关 [chenyme/grok2api](https://github.com/chenyme/grok2api) 裁剪成自用版本：
一个 Go 单二进制网关 + React 管理后台 + Astro 博客，对外提供 Grok 的多账号 API 能力。

线上入口 `ddyu.online`（首页 = 博客），创意工坊在 `/studio`，管理后台在 `/admin`。

## 能力

| 能力 | 接口 | 上游渠道 |
|---|---|---|
| 对话 / 工具调用 | `/v1/responses`、`/v1/chat/completions`、`/v1/messages` | `grok_build` |
| 生图 | `/v1/images/generations` | `grok_web` |
| 图编 | `/v1/images/edits` | `grok_web` |
| 文生视频 | `/v1/videos/generations` | `grok_web` |
| 账号注册 | `tools/grok-bytao`（独立模块） | — |

**明确不做**：Grok Console 渠道、语音（TTS/STT/Realtime）、图生视频、视频编辑 / 延长。

当前库基线：205 个 `grok_build`（启用 204）+ 307 个 `grok_web`；实时数字以管理端「账号」页为准。

## 技术栈

| 层 | 选择 |
|---|---|
| 后端 | Go 1.26，分层（`domain` / `application` / `infra` / `transport`） |
| 数据库 | SQLite（`glebarez/sqlite`，纯 Go 无 CGO）；Redis 可选 |
| 前端 | React 19 + Vite + TypeScript + Tailwind 4 + shadcn/ui |
| 博客 | Astro（独立构建，产物进 `static/blog`） |
| 部署 | 单二进制 + systemd + Nginx / Cloudflare Tunnel |

## 目录

```text
backend/            Go 网关（cmd/grok2api 为入口，internal/ 为全部实现）
frontend/           React 管理后台 + 创意工坊
blog/               Astro 博客
deploy/             systemd、Nginx、Cloudflare Tunnel 部署物料
scripts/            运维脚本（出图验证、媒体容量、注册机导入对账、本机启停）
tools/grok-bytao/   Grok 账号注册机（独立模块）
docs/开发文档.md     唯一开发文档（接手先读这份）
```

## 本机运行（Windows）

```powershell
# 首次：生成 config.yaml 与随机密钥
./scripts/bootstrap-lab-config.sh

# 一键启停（自动拉起代理并做健康检查）
scripts/local/启动站点.bat
scripts/local/停止站点.bat
```

源码方式：

```bash
make run          # 读取 config.yaml，监听 127.0.0.1:8000
make frontend     # 构建前端产物
make check        # go build + vet + test + 前端 lint/build + 博客构建
```

## 服务器部署

物料与步骤见 [deploy/README.md](./deploy/README.md)：交叉编译单二进制 → systemd →
Nginx 或 Cloudflare Tunnel → 备份脚本。公网部署前逐项过一遍
`docs/开发文档.md` 的「八、安全清单」。

## 配置要点

- `config.yaml` 含 `jwtSecret`、`credentialEncryptionKey`，**已被 .gitignore 排除，绝不入库**。
- `credentialEncryptionKey` 一旦更换，全部账号凭据报废；备份时必须与 `data/backend.db` 一起。
- 本机纯 HTTP 调试时 `auth.secureCookies` 必须为 `false`，否则登录后刷新即掉线。
- 媒体容量、Statsig 签名、Cloudflare clearance 等字段是 `yaml:"-"`，**只能走运行时设置 / 管理接口**修改。
- `bootstrapAdmin` 仅在首次启动生效，创建成功后删掉该段并重启。

## 常用脚本

| 脚本 | 用途 |
|---|---|
| `scripts/check_web_image.py` | 真实调生图接口，落盘留证 |
| `scripts/set_media_capacity.py` | 调整媒体容量（运行时设置） |
| `scripts/set_admin_hash.py` | 重置管理员口令哈希 |
| `scripts/import_bytao_to_ddyu.py` | 注册机账本导入号池（幂等） |
| `scripts/reconcile_bytao_accounts.py` | 注册机账本 vs 号池只读对账 |

注册机用法见 [tools/grok-bytao/README.md](./tools/grok-bytao/README.md)。

## 致谢

上游项目 [chenyme/grok2api](https://github.com/chenyme/grok2api)，MIT License。
本项目在其基础上裁剪渠道、替换部署方式并维护自己的账号池。
