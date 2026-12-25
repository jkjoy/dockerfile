# Docker Images
Dockerfile

## Mastodon Telegram Bot

[mastodon-tgbot](mastodon-tgbot/README.md)：基于 Python 的多用户 Fediverse（兼容 Mastodon、Pleroma / Akkoma、GoToSocial、Hollo、Misskey / Sharkey / Firefish）× Telegram 实时通知与交互机器人，支持 OAuth / MiAuth 自动识别授权、WebSocket 实时通知推送（自动回退轮询）、内联按钮点赞/转嘟/收藏/回复、引用回复、首页时间线拉取（`/home`）、图文/多图发帖及 HTTP/SOCKS5 代理。镜像为 `jkjoy/mastodon-tgbot:latest`（支持 amd64、arm64）。

## sub2api 图片工作台

[sub2api-image](sub2api-image/README.md)：通过 sub2api 生成图片，游客/注册/付费用户每日分别可生成 3/10/100 张，支持管理员手动升级账号、个人历史浏览与原图下载；Node.js + SQLite，支持 Docker Compose 持久化部署。

## Simple PHP Blog

[simple-php-blog](simple-php-blog/README.md)：Alpine + PHP 8.4 CLI + SQLite，支持 amd64、arm64，包含安装与持久化验证。镜像为 `jkjoy/simple-php-blog:latest`。

## 独立 QQ 双向通道

[qq-channel](qq-channel/README.md)：使用腾讯 Node.js SDK，通过 WebSocket 提供 QQ 私聊、群聊通知及固定博客管理指令。无需模型或公网事件回调地址；支持持久队列、目标绑定、白名单、签名回调和 Typecho Enhancement 1.5.0+。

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

```
docker run -d \
  --name=pleroma \
  -e INSTANCE_NAME=Pleroma \
  -e DOMAIN=miantiao.me \
  -e DB_HOST=pleroma.aivencloud.com \
  -e DB_PORT=28404 \
  -e DB_NAME=pleroma \
  -e DB_USER=avnadmin \
  -e DB_PASS=AVNS_password \
  -p 4000:4000 \
  jkjoy/pleroma-on-cloud
```
### 开始部署此项目

**注意修改环境变量** 为你自己的域名和数据库地址

```env
INSTANCE_NAME=Pleroma # 实例英文名称
DOMAIN=miantiao.me # 实例域名
DB_HOST=pleroma.aivencloud.com # 数据库主机地址
DB_PORT=28404 # 数据库端口
DB_NAME=pleroma # 数据库名称
DB_USER=avnadmin # 数据库用户名
DB_PASS=AVNS_password # 数据库密码
```

### 使用云平台的 Console/Shell 功能

注册你的管理员账号（Zeabur 不支持此功能建议本地/其他平台部署创建账号后再部署到 Zeabur）
```bash
./bin/pleroma_ctl user new fakeadmin admin@test.net --admin
```

### 云平台绑定域名

管理员账号登录，进入后台配置实例信息（文件存储，Email通知等等）

   - 管理界面路径是 `/pleroma/admin/#/`
   - 修改前端为 soapbox 方法：在 Settings - Frontend - Primary 中，修改 Name 为 `soapbox` Reference 为 `static`


## Mastodon to QQBOT

环境变量配置（可选）
MASTODON_INSTANCE: Mastodon 实例地址（如 https://your-instance.social）
MASTODON_TOKEN: Mastodon 访问令牌
QQ_API: NoneBot QQ机器人API，默认 "https://bot.0tz.top/send_private_msg"
QQ_ID: 目标QQ号，默认 "80116747"
CHECK_INTERVAL: 检查间隔秒数，默认 300（5分钟）

### 使用
```bash
docker run -d \
  -e MASTODON_INSTANCE="https://你的mastodon实例" \
  -e MASTODON_TOKEN="你的token" \
  -e QQ_ID="80116747" \
  jkjoy/mastodon2qqbot
```

或者 docker-compose.yaml
```yaml
services:
  mastodon2qqbot:
    image: jkjoy/mastodon2qqbot
    environment:
      QQ_API: https://bot.0tz.top/send_private_msg
      QQ_ID: 80116747
      MASTODON_INSTANCE: https://你的mastodon实例
      MASTODON_TOKEN: 你的token
      CHECK_INTERVAL: 300
    restart: always
    volumes:
      - ./data:/app
```
