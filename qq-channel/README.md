# QQ 工具机器人

使用腾讯 [qqbot-nodejs SDK](https://github.com/tencent-connect/qqbot-nodejs) 通过 WebSocket 连接 QQ。IP 查询和二维码生成都在本地完成，不需要额外的服务、模型或公网回调地址。

## 在 QQ 中使用

私聊直接发送，群聊先 **@机器人**。命令前可加 `/`，英文命令不区分大小写。

| 示例 | 回复 |
| --- | --- |
| `帮助`、`/help` | 指令示例 |
| `我的ID`、`/id` | 当前用户 OpenID；群内同时显示群 OpenID |
| `IP 114.114.114.114`、`/ip 2400:3200::1` | 查询指定 IPv4 或 IPv6 的归属地、运营商、ASN 和参考坐标，以离线库收录为准 |
| `二维码 你好，世界`、`/qrcode https://example.com` | 直接回复 PNG 图片，内容可包含空格和换行 |
| `/qr --size=512 --fg=#123456 --bg=#FFFFFF 你好` | 自定义尺寸、前景色和背景色 |
| `二维码 --format=svg 你好` | 回复 SVG 文件，需要 QQ 文件消息权限 |

二维码参数放在内容前，尺寸范围为 64–2048 像素，默认 256；格式为 `png`（默认）或 `svg`；颜色使用六位十六进制值，默认黑色前景、白色背景。正文以 `--` 开头时使用 `二维码 -- --正文`。链接只编码进图片，不会访问该地址。

## 部署

1. 在 [QQ 开放平台](https://q.qq.com/) 取得 AppID 和 AppSecret，开通 WebSocket 私聊、群聊及所需的媒体消息权限，按平台要求设置测试成员、群和出口 IP。机器人接收 `C2C_MESSAGE_CREATE` 和 `GROUP_AT_MESSAGE_CREATE`。
2. 在 `qq-channel` 目录复制 `.env.example` 为 `.env`，填写 `QQ_APP_ID` 和 `QQ_APP_SECRET`。已有配置只需保留 QQ 凭据和运行目录、端口设置。
3. 从当前源码构建并启动：

```bash
docker compose up -d --build
docker compose logs --tail=50 qq-channel
curl http://127.0.0.1:8080/readyz
```

HTTP 仅提供 `GET /healthz`（进程和 SQLite）与 `GET /readyz`（另需连接 QQ，未连接返回 503）。升级后不再处理旧的主动通知、绑定和管理指令；不会删除已有数据卷。需要主动通知时请使用 [QQ 官方机器人通知服务](../qq-official-bot/README.md)。

镜像内置 `geoip/` 下的 GeoLite2 City、ASN 和纯真 IPv4 数据库。默认优先显示中文地名，国内 IPv4 用纯真库补充地区和运营商。需要更新时，可只读挂载自有数据库并设置 `CITY_DB_PATH`、`ASN_DB_PATH`、`QQWRY_PATH`，重启后生效。数据库与 `/data` 中的 SQLite 回复队列分开存放。

单用户每分钟最多接受 10 条有效指令。断线时暂停回复，重连后继续，每条最多尝试 5 次。处理结束后清除队列中的消息正文，去重记录保留 30 天。更换 AppID 需使用新数据卷。

## 本地验证

使用 Node.js 24+，在 `qq-channel` 目录执行：

```bash
npm ci --ignore-scripts
npm test
```

测试使用本地 HTTP 和 WebSocket 模拟 QQ 网关，验证实际 SDK 的文本、图片和文件回复，无需真实机器人凭据。
