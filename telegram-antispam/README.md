# Telegram 群组反垃圾机器人

用 Telegram Bot API 长轮询接收群消息。命中规则后核实发言人身份，先删除违规消息，再调用 `banChatMember` 将成员踢出并封禁，不设自动解封时间。封禁只针对事发群，不是全局拉黑。

**建议在超级群使用。** Telegram 明确保证超级群中被封禁者无法自行重新加入；普通群没有同等保证。超级群封禁会同时撤销该成员的其他消息，解除封禁不能恢复已删除的消息。请先试运行。

## Docker Compose 部署

1. 向 [@BotFather](https://t.me/BotFather) 发送 `/newbot`，创建一个专用机器人并取得 Token。不要把 Token 发到群里或提交到 Git。
2. 在本目录用 [.env.example](.env.example) 创建本地 `.env`，填入 `TELEGRAM_BOT_TOKEN`，先保留 `DRY_RUN=true`。例如在 PowerShell 执行 `Copy-Item .env.example .env`，在 Linux 执行 `cp .env.example .env`。
3. 启动服务并查看日志：

   ```sh
   docker compose up -d --build
   docker compose logs -f
   ```

4. 将机器人加入群并设为管理员，授予 **删除消息** 和 **封禁用户（限制成员）** 两项权限。管理员机器人可以读群消息，无需关闭隐私模式。日志中可看到 `chat=-100...` 和权限变更，超级群应显示 `can_delete=true can_restrict=true`。
5. 先在测试群确认日志显示 `dry_run=true`，再用普通成员账号发送「招聘兼职刷单，日结」。预期出现 `rule=task_scam dry_run=true`，不会删消息或封禁。管理员发送会被跳过。
6. 把目标群 ID 填入 `ALLOWED_CHATS`，确认规则后将 `DRY_RUN` 改为 `false`，执行 `docker compose up -d` 使配置生效。正式处罚成功的日志为 `deleted=true banned=true`。

应用只需能访问 `api.telegram.org`，无需数据库、域名或入站端口。每个 Token 只运行一个实例，不能同时用于 Webhook 或其他长轮询服务。

## 成员举报

在普通群或超级群内回复可疑消息，发送 `/report`、`/report@机器人用户名` 或「举报」。机器人会回复原消息，发起 10 分钟的非匿名单选投票，投票题目会写明处罚方式。请确保机器人可以发起投票、删除消息和限制成员。`DRY_RUN=true` 时只记录举报，不发起投票。

- **满 4 名不同群成员赞成**，立即结束投票，删除被举报的原消息和发起举报的指令。普通群不支持单独禁言，因此将发言人移出群组；超级群则禁言发言人，直至管理员手动解除。
- 举报不自动投票，举报人可以另投一票。只统计经核验的群成员赞成票，不计算被举报人、机器人或以频道身份投出的票。反对票不抵消赞成票，超时未达标不处罚。
- 不接受自我举报、跨群引用、超过 48 小时的消息或针对群主、管理员、白名单、机器人和匿名身份的举报。执行前会再次核实被举报人身份。
- 同一群内，每条消息、每位举报人同时只能有一场进行中的投票。投票状态保存在内存中，机器人重启后原投票不再触发处罚，需要重新举报。

普通群使用 [banChatMember](https://core.telegram.org/bots/api#banchatmember) 移除成员，Telegram 不保证其无法重新加入。超级群使用 [restrictChatMember](https://core.telegram.org/bots/api#restrictchatmember) 禁言，接口失败时不会改为踢人。自动广告规则命中时仍按原有逻辑封禁。

## 配置

| 环境变量 | 未设置时 | 说明 |
| --- | --- | --- |
| `TELEGRAM_BOT_TOKEN` | 必填 | BotFather 颁发的 Token |
| `DRY_RUN` | `false` | `true` 仅检查并记录，示例文件已设为 `true` |
| `ALLOWED_CHATS` | 所有群 | 仅处理指定群，多个负数 ID 用英文逗号分隔。群升级为超级群后需更新 ID |
| `EXEMPT_USERS` | 空 | 豁免用户的正数 ID，英文逗号分隔，对所有受管群生效 |
| `BUILTIN_RULES` | `true` | 同时启用中文和多语言广告规则 |
| `BLOCK_KEYWORDS` | 空 | 自定义违规短语，用中英文逗号分隔，任一子串命中即处理 |
| `BLOCK_REGEX` | 空 | 一条 [Go 正则表达式](https://pkg.go.dev/regexp/syntax)，可用 `|` 组合，匹配原文或隐藏链接。建议在 `.env` 中使用单引号 |

按群规添加规则的例子（ID 和域名均为示例）：

```dotenv
ALLOWED_CHATS=-1001234567890,-1009876543210
EXEMPT_USERS=123456789,987654321
BLOCK_KEYWORDS=代办假证,出售账号
BLOCK_REGEX='(?i)https?://(www\.)?spam\.example([/:?#]|$)'
```

自定义关键词忽略大小写、空白、常见零宽字符和全角 ASCII 差异，保留标点。自定义规则独立生效，即使在反诈提醒中出现也会处罚，避免只写「广告」「兼职」等常用词。关闭内置规则时至少要设置一条自定义规则。每次修改 `.env` 后执行 `docker compose up -d`，仅重启容器不会读取新配置。

## 识别范围

- 检查新消息和编辑后的文字、图片或视频等媒体说明、文字背后的链接。不会访问链接、识别图片中的文字或分析音视频。
- 内置规则覆盖中文、英语、俄语、阿拉伯语、西班牙语、葡萄牙语、法语、德语、印尼语、越南语、印地语、土耳其语、日语和韩语的部分常见话术。匹配在本地完成，不需要翻译服务。
- 中文规则识别刷单招募、博彩引流等。外语规则结合收益承诺、博彩奖励、虚假空投、刷粉或促销话术与链接、账号、私聊邀请等引流信号进行判断。各语言覆盖范围不同，不会仅因消息是外语或含链接就处罚。
- 例如，`Earn $500 daily! DM me` 会命中 `income_scam`；`Is this a scam? Earn $500 daily! DM me` 会作为反诈提问跳过。可以先在试运行模式下测试。规则可能漏判或误判。
- 跳过私聊、频道、群主、管理员、机器人、匿名管理员和以频道身份发言的消息。每次命中后查询发言人当前身份，无法确认时不处罚。发完即退群的用户仍会尝试封禁；已封禁者只尝试清理命中的消息。
- 日志记录群、用户、消息 ID、命中规则和处理结果，不记录原文或 Token。自动拦截不发送群内通知。

## 故障处理

- **误封**：先停用机器人（`docker compose stop`），在 Telegram 群管理的已移除用户列表里解除封禁。调整规则后用试运行模式验证，再正式启用。
- **错误 401、404 或 409**：检查 Token，确保没有其他程序使用同一机器人接收更新，且该机器人未启用 Webhook。
- **删除或封禁失败**：检查管理员权限和日志中的具体方法。Telegram [删除消息](https://core.telegram.org/bots/api#deletemessage) 通常限发送后 48 小时内。即使删除失败，仍会独立尝试[封禁](https://core.telegram.org/bots/api#banchatmember)。

本地开发使用 Go 1.24 或更高版本，执行 `go test ./...` 和 `go vet ./...`。直接运行 `go run .` 时需向进程提供环境变量，程序本身不读取 `.env`。
