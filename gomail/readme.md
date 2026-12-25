# Gomail Suite

Go + SQLite 实现的 SMTP 发信 API 服务。通过后台配置和测试 SMTP、管理 API Key、查看发信日志。

## 启动

```powershell
$env:ADMIN_TOKEN="change-me-admin-token"
$env:GOADMIN_USER="admin"
$env:GOADMIN_PASSWORD="change-me-goadmin-password"
$env:ADDR=":8080"
$env:DB_PATH="gomail.db"
go run .
```

在 `gomail` 目录独立构建和运行：

```bash
docker build -t gomail-suite .
docker run -d \
  --name gomail-suite \
  -p 8080:8080 \
  -e ADMIN_TOKEN=change-me-admin-token \
  -e GOADMIN_USER=admin \
  -e GOADMIN_PASSWORD=change-me-goadmin-password \
  -e DB_PATH=/data/gomail.db \
  -v gomail-data:/data \
  gomail-suite
```

环境变量：

- `ADMIN_TOKEN`：管理员令牌，必填。
- `GOADMIN_USER`：GoAdmin 后台初始管理员账号，默认 `admin`，只在首次初始化后台用户时使用。
- `GOADMIN_PASSWORD`：GoAdmin 后台初始管理员密码，默认 `admin`，只在首次初始化后台用户时使用。
- `ADDR`：监听地址，默认 `:8080`。
- `DB_PATH`：SQLite 文件路径，默认 `gomail.db`。

后台地址：

- API 调用文档首页：`http://localhost:8080/`
- `http://localhost:8080/admin`
- SMTP 配置与测试：`/admin/tools/smtp`
- API Key 管理：`/admin/tools/api-keys`
- 发信日志：`/admin/info/email_logs`

## 权限设计

- 后台管理接口：`Authorization: Bearer <ADMIN_TOKEN>` 或 `X-Admin-Token: <ADMIN_TOKEN>`。
- GoAdmin 后台：使用 GoAdmin 登录账号密码，和 `ADMIN_TOKEN` 分开。
- 业务接口：`Authorization: Bearer <API_KEY>`。
- API Key 只保存 SHA-256 哈希，创建时只返回一次明文。
- 仅支持 `send:mail` 权限。升级后原有发信权限保留，原先没有发信权限的密钥不会获得该权限。
- 创建 API Key 时如果不传 `permissions`，默认只授予 `send:mail`。
- SMTP 密码不会在查询接口返回，只返回 `password_set`。
- GoAdmin 后台中的 API Key 表为只读；创建和撤销 Key 仍通过后台管理 API，避免在后台表单里直接写入无效哈希或泄露明文。

## 路由分配

| 路由 | 方法 | 权限 | 说明 |
|---|---:|---|---|
| `/healthz` | GET | 无 | 健康检查 |
| `/admin` | GET | GoAdmin 登录 | 后台仪表盘 |
| `/api/admin/smtp` | GET/PUT | `ADMIN_TOKEN` | SMTP 配置 |
| `/api/admin/test-email` | POST | `ADMIN_TOKEN` | 发送测试邮件 |
| `/api/admin/api-keys` | GET/POST | `ADMIN_TOKEN` | API Key 管理 |
| `/api/admin/api-keys/{id}` | DELETE | `ADMIN_TOKEN` | 撤销 API Key |
| `/api/v1/mail/send` | POST | `send:mail` | 发信 |

## 后台接口

### 设置 SMTP

`PUT /api/admin/smtp`

```json
{
  "host": "smtp.example.com",
  "port": 587,
  "username": "user@example.com",
  "password": "smtp-password",
  "from_email": "user@example.com",
  "from_name": "Gomail",
  "encryption": "starttls"
}
```

`encryption` 可选值：

- `starttls`：常用于 587，先连接再升级 TLS。
- `tls`：也就是常说的 SSL/SMTPS，常用于 465。
- `none`：不加密，只建议受信任的内网 relay。

更新 SMTP 时如果不传 `password`，会保留旧密码。
如果 `username` 为空，则允许不配置密码，适合无需认证的 SMTP relay。

也可以在 GoAdmin 后台的 `SMTP Config` 页面维护 SMTP 配置并发送测试邮件。测试会使用当前表单值；密码框留空时会沿用已保存密码。失败时会显示 `kind`、`hint`、`status`，用于区分 DNS、端口、加密方式、认证或收件人被拒绝等问题。

### 查看 SMTP

`GET /api/admin/smtp`

### 创建发信 Key

`POST /api/admin/api-keys`

```json
{
  "name": "production-app",
  "permissions": ["send:mail"],
  "expires_at": "2026-12-31T00:00:00Z"
}
```

响应中的 `key` 是唯一一次返回的明文 API Key。

### 查看 Key

`GET /api/admin/api-keys`

### 撤销 Key

`DELETE /api/admin/api-keys/{id}`

### 发送测试邮件

`POST /api/admin/test-email`

```json
{
  "to": ["receiver@example.com"],
  "subject": "SMTP test",
  "text": "hello"
}
```

## 发信接口

`POST /api/v1/mail/send`

```json
{
  "to": ["to@example.com"],
  "cc": ["cc@example.com"],
  "bcc": ["bcc@example.com"],
  "subject": "Hello",
  "text": "Plain text body",
  "html": "<p>HTML body</p>",
  "reply_to": "support@example.com"
}
```

规则：

- `to`、`cc`、`bcc` 至少要有一个收件人。
- 单次最多 100 个收件人。
- `subject` 必填。
- `text` 和 `html` 至少填一个；两者都填时发送 `multipart/alternative`。
- 发件人固定使用后台 SMTP 配置里的 `from_email` 和 `from_name`，避免调用方伪造发件人。

示例：

```powershell
curl.exe -X POST http://localhost:8080/api/v1/mail/send `
  -H "Authorization: Bearer gm_xxx" `
  -H "Content-Type: application/json" `
  -d '{"to":["to@example.com"],"subject":"Hello","text":"Hi"}'
```
