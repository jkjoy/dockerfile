# Mastodon Telegram Bot

一个基于 Python（`python-telegram-bot` + `aiohttp` + `aiosqlite`）构建的多用户 **Fediverse（Mastodon / Pleroma / Akkoma / GoToSocial / Hollo / Misskey / Sharkey / Firefish）× Telegram 实时通知与交互机器人**，主打 **Docker 一键部署**。

## 核心功能

- **全系 Fediverse 多后端兼容**
  - **Mastodon 协议系**：Mastodon、Pleroma / Akkoma、GoToSocial、Hollo（及同类兼容端）。
    - 自动识别后端类型（`/api/v2/instance`、`/api/v1/instance`、`/nodeinfo/2.0`）。
    - OAuth 注册与令牌交换严格使用 RFC 6749 表单编码（兼容 GoToSocial `/oauth/token`）；兼容 Snowflake / FlakeID / ULID 全字符串 ID。
    - WebSocket 自动适配流名与鉴权方式（GoToSocial 使用 `stream=user` + `access_token` 查询参数，Pleroma/Akkoma 自动使用查询参数鉴权；Hollo 及禁用 WebSocket 的实例自动无感切换为 REST 定时轮询模式）。
    - 媒体上传支持 `/api/v2/media` → `/api/v1/media` 自动降级（兼容旧版 Pleroma）；支持 Pleroma 表情回应（`pleroma:emoji_reaction`）与 `mutuals_only`/`local` 扩展可见性。
  - **Misskey 协议系**：Misskey、Sharkey、Firefish、Iceshrimp、Calckey、CherryPick。
    - 发送 `/login 实例域名` 自动识别 Misskey 系实例，采用 **MiAuth** 一键授权（浏览器同意后直接点击机器人内联按钮完成绑定，无需复制授权码）；`/login_token` 同样自动识别。
    - 原生对接 Misskey `main` 频道 WebSocket 实时通知与 `POST /api/i/notifications` 补拉去重，支持 MFM 正文渲染、表情回应点赞（`❤️`）、Renote 转帖、Favorites 收藏、Drive 媒体上传、发帖/回复与首页时间线翻页。

- **实时通知推送（WebSocket Streaming + 断线补拉）**
  - 为每个已绑定的 Mastodon 账号维护独立的 `user:notification` WebSocket 长连接（不兼容实例自动降级到 `user` 流或 REST 轮询兜底）。
  - 断线重连自动通过 `since_id` 补拉遗漏通知，SQLite 去重表保证不重推、不漏推。
  - 支持提及/回复（`mention`）、点赞（`favourite`）、转嘟（`reblog`）、关注（`follow`）、关注请求（`follow_request`）、投票结果（`poll`）、订阅嘟文（`status`）、嘟文编辑（`update`）与引用（`quote`），可通过 `/notify` 按类型开关。
- **消息内联按钮快捷操作**
  - 通知消息与已发嘟文下方自带交互按钮：**点赞/取消点赞**、**转嘟/取消转嘟**、**收藏/取消收藏**、**快捷回复**、**删除自己的嘟文（带二次确认）**，按钮状态实时同步。
  - 关注请求通知支持直接在 Telegram 点击 **同意关注 / 拒绝请求**；新关注通知支持一键 **回关 / 取消关注**。
- **引用回复 & 主动发嘟（支持图文与多图相册）**
  - 在 Telegram 中直接 **引用回复（Reply）** 任意 Mastodon 通知或已发嘟文，即可将其发布为该嘟文的回复（自动带 `@作者` 并保留合适的私密/仅关注者可见性）。
  - 私聊直接发文字、图片、视频、音频或 **多图相册（自动合并为一条多图嘟文）** 即可发嘟，也支持 `/post`、`/cw 折叠标题 | 正文`、可见性前缀（`!unlisted` / `!private` / `!direct`）与 `CW: 标题` 换行语法。
- **首页时间线浏览与互动**
  - 使用 `/home [条数]`（别名 `/timeline`、`/tl`）随时拉取当前账号的首页时间线（默认 5 条，最多单次 15 条），自动识别转嘟（显示转嘟者与原作者）、内容警告 CW、投票与媒体附件。
  - 时间线里的每条嘟文同样支持下方内联按钮（点赞/转嘟/收藏/回复）以及直接 **引用回复**，底部提供 **⬇️ 加载更早** 与 **🔄 刷新最新** 翻页按钮。
- **多用户 & 多账号管理**
  - 支持标准 Mastodon OAuth 授权绑定（`/login`）或 Access Token 绑定（`/login_token`，自动撤回含 Token 的消息）。
  - 同一 Telegram 用户可绑定多个 Mastodon 账号，使用 `/accounts` 随时切换默认发嘟账号、暂停/恢复实时推送或解绑。
  - 支持配置 `ALLOWED_TELEGRAM_USERS` 白名单（留空为开放多用户，填写则限制为指定用户）。
  - 支持配置 `ENCRYPTION_KEY` 对 SQLite 中的 Mastodon Token 进行 Fernet 加密存储。
- **完整代理支持**
  - 原生支持 `HTTP / HTTPS / SOCKS5 / SOCKS5h` 代理，可全局配置 `PROXY_URL`，也可分别单独配置 `TELEGRAM_PROXY_URL` 与 `MASTODON_PROXY_URL`。

---

## 快速开始（Docker 部署推荐）

### 1. 准备配置文件

```bash
cp .env.example .env
```

编辑 `.env`，至少填写 `TELEGRAM_BOT_TOKEN`（从 Telegram `@BotFather` 创建机器人获取）：

```env
TELEGRAM_BOT_TOKEN=123456:ABC-DEF...
# 可选：仅允许指定用户使用（留空表示开放多用户）
ALLOWED_TELEGRAM_USERS=
# 可选：加密存储数据库中的 Mastodon Token
ENCRYPTION_KEY=replace-with-a-random-secret
```

### 2. 启动容器

直接使用 Docker Hub 预构建镜像 `jkjoy/mastodon-tgbot:latest`（支持 `linux/amd64` 与 `linux/arm64`）：

```bash
docker compose pull
docker compose up -d
```

或者使用 `docker run` 一键启动：

```bash
docker run -d \
  --name mastodon-tgbot \
  --restart unless-stopped \
  --env-file .env \
  -v ./data:/app/data \
  jkjoy/mastodon-tgbot:latest
```

查看运行日志：

```bash
docker compose logs -f
```

SQLite 数据库持久化保存在宿主机 `./data/bot.db`。

### 3. 代理配置说明（Docker 环境）

如果运行环境需要代理访问 Telegram 或 Mastodon：

1. 在 `.env` 中设置：
   ```env
   PROXY_URL=socks5h://host.docker.internal:7890
   # 或仅代理 Telegram：
   # TELEGRAM_PROXY_URL=http://host.docker.internal:7890
   ```
2. Linux 宿主机取消 `docker-compose.yml` 中 `extra_hosts` 的注释，确保容器内可解析 `host.docker.internal`。

---

## 本地运行 / systemd 部署

需要 Python 3.11+：

```bash
python3 -m venv .venv
source .venv/bin/activate
pip install -r requirements.txt
cp .env.example .env
# 编辑 .env 后启动
python -m app.main
```

Linux 服务器使用 systemd 守护运行可参考 [deploy/mastodon-tgbot.service](deploy/mastodon-tgbot.service)。

---

## 常用命令一览

| 命令 | 说明 |
| --- | --- |
| `/start` / `/help` | 查看功能指南与交互说明 |
| `/login [实例域名]` | 通过 OAuth 授权绑定 Mastodon 账号（如 `/login mastodon.social`） |
| `/login_token <实例> <Token>` | 直接使用 Access Token 绑定（自动尝试删除敏感消息） |
| `/accounts` | 查看已绑定账号，切换默认发嘟账号、暂停推送或解绑 |
| `/home [条数]` | 查看/拉取首页时间线（别名 `/timeline`、`/tl`，默认 5 条，支持翻页与互动） |
| `/post <内容>` | 使用当前默认账号发布新嘟文（别名 `/toot`） |
| `/cw <警告标题> \| <正文>` | 发布带内容警告 (CW) 的嘟文 |
| `/visibility [public\|unlisted\|private\|direct]` | 调整默认发嘟可见性 |
| `/notify` | 开启/关闭各类 Mastodon 实时通知推送 |
| `/settings` | 开关私聊直发模式及其他偏好设置 |
| `/status` | 查看各账号 WebSocket 实时通知流状态 |
| `/cancel` | 取消当前登录或回复输入状态 |

---

## 本地测试

```bash
pip install -r requirements-dev.txt
pytest -v
```
