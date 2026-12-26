# Docker Images
Dockerfile

## Telegram 群组反垃圾机器人

[telegram-antispam](telegram-antispam/README.md)：命中多语言广告或自定义违规规则时，自动删除消息并封禁发言人。成员也可回复消息发起举报，满 4 人赞成后删帖，普通群移除发言人，超级群禁言。支持管理员豁免、指定群组、用户白名单和试运行。Go + Docker Compose，无需开放端口。

## Mastodon Telegram Bot

[mastodon-tgbot](mastodon-tgbot/README.md)：基于 Python 的多用户 Fediverse（兼容 Mastodon、Pleroma / Akkoma、GoToSocial、Hollo、Misskey / Sharkey / Firefish）× Telegram 实时通知与交互机器人，支持 OAuth / MiAuth 自动识别授权、WebSocket 实时通知推送（自动回退轮询）、内联按钮点赞/转嘟/收藏/回复、引用回复、首页时间线拉取（`/home`）、图文/多图发帖及 HTTP/SOCKS5 代理。镜像为 `jkjoy/mastodon-tgbot:latest`（支持 amd64、arm64）。

## sub2api 图片工作台

[sub2api-image](sub2api-image/README.md)：通过 sub2api 生成图片，游客/注册/付费用户每日分别可生成 3/10/100 张，支持管理员手动升级账号、个人历史浏览与原图下载；Node.js + SQLite，支持 Docker Compose 持久化部署。

## Simple PHP Blog

[simple-php-blog](simple-php-blog/README.md)：Alpine + PHP 8.4 CLI + SQLite，支持 amd64、arm64，包含安装与持久化验证。镜像为 `jkjoy/simple-php-blog:latest`。

## QQ 工具机器人

[qq-channel](qq-channel/README.md)：通过 QQ 官方 WebSocket 接收私聊和群内 @ 消息。发送 `IP 8.8.8.8` 查询离线归属地，或发送 `二维码 你好` 生成图片；支持 IPv6、SVG 文件和自定义尺寸、颜色，无需额外服务。

## QQ 官方机器人通知服务

[qq-official-bot](qq-official-bot/README.md)：通过 QQ 官方机器人向私聊和群聊发送主动通知，提供事件验签、一次性口令绑定、持久消息队列及 Typecho Enhancement 插件接入说明。内置 [RSS / Atom 订阅](qq-official-bot/README.md#rss-订阅)，支持在 QQ 中添加、查看、退订和接收更新，无需独立 RSS 服务。

## QQ weather bot

仅支持nonebot2

Docker run

```bash
docker run -d \
  -e QQ_USER_ID=80116747 \
  -e QQBOT_API_URL=https://bot.asbid.cn \
  -e GAODE_API_KEY=你的高德APIKey \
  -e CITY_CODE=110101 \
  jkjoy/qq-weather-bot
```

### 环境变量名

|环境变量名	|说明	|默认值|
|---|---|---|
|QQ_USER_ID	|接收消息的QQ号	|80116747|
|QQBOT_API_URL	|QQBOT的API地址	|https://bot.asbid.cn/send_private_msg|
|GAODE_API_KEY	|高德地图的API Key	|无（必须指定）|
|CITY_CODE	|高德地图的城市编码（ADCode）	|110101（北京）|
|SEND_FREQUENCY_MINUTES|发送频率（分钟）|60|
|REQUEST_TIMEOUT|请求超时时间（秒）|10|
|MAX_RETRIES|最大重试次数|3|
|SEND_FREQUENCY_MINUTES|发送频率（分钟）|60|

## Wordpress use Sqlite

```bash
    docker run -d -p 80:80 jkjoy/wordpress
```


### 环境变量
```
    environment:
      - FORCE_SSL_LOGIN=false #默认为true  强制https登录
      - FORCE_SSL_ADMIN=false #默认为true  强制https管理后台
      - HTTPS_ENABLED=false #默认为true  启用https
```
## KMS Server

```bash 
docker run -d -p 1688:1688 8080:8080 --name kms-server jkjoy/kms
```
8080 端口为默认的html页面端口
1688 端口为kms服务端口

## Typecho Use Sqlite

```bash 
docker run -d -p 80:80 jkjoy/typecho
```

映射目录
```
-v /typecho:/app/data
```
## PHP8.3

## 我做了什么

- 增加拓展 `redis` `pdo_mysql` `mysqli` `gd` `intl` `opcache`
- 修改`upload_max_filesize`的值为`100MB`
- 修改`post_max_size`的值为`100MB`
- 增加`Typecho`的固定链接伪静态

## 使用
需要映射网站根目录路径 /app 到宿主机以实现持久化数据

需要映射容器端口 `80`
## 步骤

### 创建目录

```bash
mkdir data
chown -R 101:101 ./data
docker run -d -p 80:80 -v ./data:/app jkjoy/php83
```
赋予本地目录权限

```bash
mkdir data
chown -R 101:101 ./data
```

使用`docker-compose.yaml`

```yaml
services:
  php83:
    image: jkjoy/php83
    container_name: php83
    restart: always
    ports:
      - '8080:80'
    volumes:
      - ./data:/app
```

自动检测`Typecho`是否安装,如果没有安装会自动从`github`拉取最新稳定版本并解压到`/app`目录下
也可以拉取`mysql`镜像作为网站数据库,也可以使用`sqlite`.

```yaml
services:
  php83:
    image: jkjoy/php83
    container_name: typecho
    restart: always
    ports:
      - '9000:80'
    volumes:
      - ./data:/app
    depends_on:
      mysql:
        condition: service_healthy
    networks:
      - typecho_network

  mysql:
    image: mysql:8
    container_name: db
    restart: always
    environment:
      MYSQL_ROOT_PASSWORD: typecho #自行修改
      MYSQL_DATABASE: typecho #自行修改
      MYSQL_USER: typecho #自行修改
      MYSQL_PASSWORD: typecho #自行修改
    ports:
      - "3306:3306"
    volumes:
      - ./mysql:/var/lib/mysql
    networks:
      - typecho_network

  phpmyadmin:
    image: phpmyadmin
    container_name: phpmyadmin
    restart: always
    environment:
      PMA_HOST: db
    ports:
      - "8800:80"
    networks:
      - typecho_network

networks:
  typecho_network:
    driver: bridge
```

### 反向代理

nginx可能需要加入

```js
proxy_set_header X-Forwarded-Proto $scheme; 
```
来传递协议,避免出现协议混淆

## Webhook

```bash
docker run -d \
  --name=webhook \
  -e TZ=America/New_York `#optional` \
  -v /path/to/appdata/config:/config:ro \
  -p 9000:9000 \
  --restart always \
  jkjoy/webhook:alpine \
  -verbose -hooks=hooks.yml -hotreload
```

## Pleroma on cloud

```bash
docker run -d \
  --name=pleroma \
  -e INSTANCE_NAME=Pleroma \
  -e DOMAIN=miantiao.me \
  -e ADMIN_EMAIL=admin@miantiao.me \
  -e NOTIFY_EMAIL=noreply@miantiao.me \
  -e DB_HOST=pleroma.aivencloud.com \
  -e DB_PORT=28404 \
  -e DB_NAME=pleroma \
  -e DB_USER=avnadmin \
  -e DB_PASS=AVNS_password \
  -p 4000:4000 \
  jkjoy/pleroma-on-cloud
```

### 配置环境变量

部署前，请将示例中的实例名称、域名、邮箱和数据库连接信息替换为自己的配置。

```env
INSTANCE_NAME=Pleroma # 实例名称
DOMAIN=miantiao.me # 实例域名
ADMIN_EMAIL=admin@miantiao.me # 实例管理员联系邮箱
NOTIFY_EMAIL=noreply@miantiao.me # 通知邮件的发件人邮箱
DB_HOST=pleroma.aivencloud.com # 数据库主机地址
DB_PORT=28404 # 数据库端口
DB_NAME=pleroma # 数据库名称
DB_USER=avnadmin # 数据库用户名
DB_PASS=AVNS_password # 数据库密码
```

两个邮箱可以使用同一地址。Pleroma 优先使用 `NOTIFY_EMAIL` 作为发件人，未设置时使用 `ADMIN_EMAIL`。如果两者都未设置，创建账号时可能会在生成注册邮件的步骤报错。

### 创建管理员账号

在云平台的 Console/Shell 中进入 Pleroma 容器，将 `fakeadmin` 和 `admin@miantiao.me` 替换为你的用户名和邮箱。如果平台不提供 Shell，可在本地或其他平台使用相同的实例域名和数据库创建账号。

```bash
./bin/pleroma_ctl user new fakeadmin admin@miantiao.me --admin
```

打开终端输出的密码重置链接，设置登录密码，无需等待邮件。

#### 创建账号时提示 `Unexpected tuple format`

如果报错包含 `{"实例名称", nil}` 和 `Swoosh.Email.from/2`，请补齐上述邮箱环境变量，并重新部署容器使配置生效。

如果日志显示 `INSERT INTO "users"` 已成功，账号已写入数据库，无需再次执行 `user new`。将以下命令中的 `fakeadmin` 替换为刚创建的用户名，在容器中补设管理员权限并生成密码重置链接。

```bash
./bin/pleroma_ctl user set fakeadmin --admin
./bin/pleroma_ctl user reset_password fakeadmin
```

### 云平台绑定域名

管理员账号登录，进入后台配置实例信息（文件存储，Email通知等等）

   - 管理界面路径是 `/pleroma/admin/#/`
   - 修改前端为 soapbox 方法：在 Settings - Frontend - Primary 中，修改 Name 为 `soapbox` Reference 为 `static`
