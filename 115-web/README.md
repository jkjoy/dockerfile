# 115 Web

单管理员、单网盘的自托管下载管理器。Vue 3 + TypeScript 前端，Go 后端和 SQLite 队列。文件写到**运行服务的主机**，关闭浏览器不影响后台任务。这里不运行官方桌面程序或 VNC，也不读取它的登录数据。

## 启动

在本目录用 Docker Compose v2 和 BuildKit 从源码构建：

```sh
cp .env.example .env
# 编辑 .env，设置独立的 ADMIN_PASSWORD，推荐至少 20 个随机字符
docker compose up -d --build
docker compose ps
```

访问 `http://127.0.0.1:8115`，默认用户名 `admin`。初次构建需要访问 npm、Go Modules 和镜像仓库。不要使用已有的 VNC 密码。密码最少 12 字节；含 `$` 或 `#` 时建议在 `.env` 中用单引号包住。远程使用可执行 `ssh -N -L 8115:127.0.0.1:8115 用户@服务器`，然后访问本地地址。公网反代需 HTTPS、转发 `X-Forwarded-Proto: https`、禁用 API 缓存、读取超时至少 110 秒，建议增加访问控制。不要对外开放配置目录。

## 连接 115

1. **网页扫码（默认）**：留空 `CLIENT_ID_115`，登录管理面板后用 115 生活 App 扫描网页二维码，在手机上核对并确认。使用第三方 [115driver v1.3.5](https://github.com/SheltonZhu/115driver/tree/v1.3.5) 的 Web 登录，无需自行申请开放平台应用或粘贴 Cookie。请遵守 115 服务条款；这不是官方 OAuth 授权，生成的是完整网页登录会话，可能使其他网页端下线，也可能因平台变更或风控而失效。仅在自己信任的服务器使用。失效后请解除绑定再扫码。
2. **开放平台扫码**：有自己的 [115 开放平台](https://open.115.com/)应用且已获设备授权、文件列表和下载权限时，填写 `CLIENT_ID_115`，运行 `docker compose up -d`，登录面板后用 115 App 扫码，并在手机上确认。
3. **刷新令牌**：也可以在面板绑定为本服务单独签发的有效 115 Open Platform Refresh Token。它不是 Cookie、Access Token 或网盘密码。令牌可能在使用后轮换，不能和其他应用或另一台实例共用。

更改 `CLIENT_ID_115` 只改变下次扫码方式，不覆盖当前绑定。现有 OpenAPI 凭据仍使用官方接口。不会读取旧客户端凭据。平台申请开放情况、可用接口、账号限制和下载速度以 115 实际返回为准。参考：[设备授权](https://www.yuque.com/115yun/open/shtpzfhewv5nag11)、[文件列表](https://www.yuque.com/115yun/open/kz9ft9a7s57ep868)、[下载地址](https://www.yuque.com/115yun/open/um8whr91bxb5997o)。

登录面板后浏览目录，勾选文件或文件夹并提交。文件以当前浏览目录为起点写入下载目录，所选文件夹会保留层级；重名文件和队列中已占用的路径跳过，不覆盖。筛选只针对当前页。任务页可暂停、继续、取消和重试。建议先用小文件验证，再测试大文件中断和恢复。

## 配置与数据

| 配置 | 默认值 | 说明 |
| --- | --- | --- |
| `ADMIN_USERNAME` / `ADMIN_PASSWORD` | `admin` / 必填 | 与 115 账号无关；面板会话 12 小时，服务重启需重新登录面板 |
| `CLIENT_ID_115` | 空 | 留空使用 115driver 网页扫码，填写自有应用 ID 则使用开放平台扫码 |
| `MAX_DOWNLOADS` | `2` | 并发任务数，1 到 8 |
| `PUID` / `PGID` | `1000` / `1000` | 容器只在初始化目录时使用 root，服务以指定非零身份运行 |
| `./config:/config` | 独立目录 | SQLite 下载记录、加密的网盘凭据和本机密钥 |
| `./downloads:/downloads` | 独立目录 | 已完成文件及 `.115-part-*` 临时文件 |

空目录自动设置属主，已有文件需自行保证运行 UID 有读写权限。配置目录使用本地文件系统，单实例独占。密钥与加密数据在同一目录，备份时要像保护密码一样保护整个目录。退出面板不会解除网盘授权；解除绑定只删除本地凭据，不会代替平台撤销授权，需先完成或取消未结束任务。历史记录和已下载文件保留。

下载目录需要支持硬链接（如本地 ext4、XFS）。断点续传依赖上游正确返回 HTTP Range；返回完整文件时从头写入。每个文件最多尝试 3 次，每次重新请求下载地址。只使用 HTTPS，HTTP 地址会尝试升级到 HTTPS；不支持 TLS 的节点会失败。完成前检查文件大小，网盘提供有效 SHA-1 时额外校验。重启后自动接续运行中的任务，暂停状态保留。取消会清理未完成临时文件。单次最多选 500 项，展开上限 5000 个文件、2000 个目录、32 层，目录展开超时 90 秒；大目录请分批提交。空目录不单独创建。

## 本地开发与测试

需要 Go 1.25+、Node.js 24。由项目根目录运行：

```sh
npm --prefix web ci
npm --prefix web run build
go test ./...
go vet ./...
export ADMIN_PASSWORD="$(openssl rand -hex 24)"
# 在当前 shell 安全保存生成的管理员密码；本地 Go 进程不自动加载 .env
go run .
```

原生进程默认绑定 `127.0.0.1:8115`，可用 `LISTEN_ADDR`、`CONFIG_DIR` 和 `DOWNLOAD_DIR` 覆盖。测试使用本地模拟上游，不包含账号，不代表真实 115 授权已通过。仓库工作流在 main 分支相关文件更新时测试并发布 `115-web` 的 amd64/arm64 镜像，依赖仓库的 `DOCKER_USER_NAME` 和 `DOCKER_ACCESS_TOKEN`。本地 Compose 不依赖预发布镜像。
