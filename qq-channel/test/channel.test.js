import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createServer } from 'node:http';
import { WebSocketServer } from 'ws';
import { QQBot } from '@tencent-connect/qqbot-nodejs';
import { settings } from '../src/config.js';
import { commandResult, parseCommand } from '../src/commands.js';
import { ChannelService } from '../src/service.js';
import { Store } from '../src/store.js';

const environment = { QQ_APP_ID: '12345', QQ_APP_SECRET: 'test-only-secret' };
function fixture(t) {
  const dataDir = mkdtempSync(join(tmpdir(), 'qq-channel-'));
  let now = Date.now();
  const calls = [];
  const config = settings({ ...environment, BOT_DATA_DIR: dataDir, BOT_PORT: '0' });
  const bot = {
    async sendText(target, message) { calls.push({ target, message }); return { id: 'receipt' }; },
    async sendImage(target, source) { calls.push({ target, source }); return { message: { id: 'image' } }; },
    async sendFile(target, source, options) { calls.push({ target, source, options }); return { message: { id: 'file' } }; },
  };
  const service = new ChannelService(config, bot, { clock: () => now });
  service.connected = true;
  t.after(async () => { await service.close(); rmSync(dataDir, { recursive: true, force: true }); });
  return { config, bot, service, calls, advance: () => { now += 600001; }, now: () => now };
}
function incoming(content, id = 'message-1', scope = 'c2c', sender = 'owner', targetId = scope === 'c2c' ? sender : 'admins') {
  return { kind: scope, rawEventType: scope === 'c2c' ? 'C2C_MESSAGE_CREATE' : 'GROUP_AT_MESSAGE_CREATE',
    senderId: sender, content, messageId: id, groupOpenid: scope === 'group' ? targetId : undefined,
    replyTarget: { scope, targetId, msgId: id } };
}

test('only QQ credentials are required and HTTP serves health checks only', async t => {
  for (const values of [{ QQ_APP_ID: 'NaN' }, { QQ_APP_SECRET: '' }, { BOT_PORT: '65536' }]) {
    assert.throws(() => settings({ ...environment, ...values }));
  }
  const { service } = fixture(t);
  await service.listen();
  const url = `http://127.0.0.1:${service.server.address().port}`;
  assert.deepEqual(await (await fetch(url + '/readyz')).json(), { ok: true, connected: true });
  service.connected = false;
  assert.equal((await fetch(url + '/readyz')).status, 503);
  assert.equal((await fetch(url + '/healthz')).status, 200);
  for (const path of ['/api/targets', '/api/bindings', '/api/notifications']) {
    assert.equal((await fetch(url + path, { method: path.endsWith('targets') ? 'GET' : 'POST' })).status, 404);
  }
  for (const value of ['绑定 ' + 'a'.repeat(32), '博客状态', '/status', '待审评论', '通过友链 1', '普通消息']) {
    assert.equal(service.ingest(incoming(value)), false);
  }
});

test('offline IP lookup uses localized City, ASN and Chinese IPv4 details', async t => {
  const { service, calls } = fixture(t);
  for (const cmd of ['IP 8.8.8.8', 'IP查询 114.114.114.114', '/ip 2400:3200::1', 'ip 127.0.0.1', 'ip example.org', '/ip']) {
    assert.equal(service.ingest(incoming(cmd, cmd)), true);
    await service.tick();
  }
  assert.match(calls[0].message, /美国 \(US\).*谷歌.*AS15169.*参考坐标/s);
  assert.match(calls[1].message, /中国 江苏 南京.*QQWry/s);
  assert.match(calls[2].message, /中国.*AS45102/s);
  assert.doesNotMatch(calls[2].message, /QQWry/);
  assert.match(calls[3].message, /没有/);
  for (const row of calls.slice(4)) assert.match(row.message, /有效的 IPv4 或 IPv6/);
});

test('QR commands preserve literal content, customize size and colors and reject invalid options', async t => {
  const { service, calls } = fixture(t);
  const content = '你好  https://example.org/?a=1&b=2\n<literal>';
  assert.equal(parseCommand('/qrcode ' + content).value, content);
  service.ingest(incoming('二维码 --size=512 ' + content));
  service.ingest(incoming('<@!12345> /qr --format=svg --fg=#123456 --bg=FFEE88 中文', 'svg', 'group'));
  await service.tick(); await service.tick();
  const png = calls[0].source.buffer;
  assert.equal(png.subarray(0, 8).toString('hex'), '89504e470d0a1a0a');
  assert.equal(png.readUInt32BE(16), 512);
  assert.deepEqual(calls[1].target, { scope: 'group', targetId: 'admins', msgId: 'svg' });
  assert.equal(calls[1].options.fileName, 'qrcode.svg');
  assert.match(calls[1].source.buffer.toString(), /^<svg .*width="256".*fill="#FFEE88".*stroke="#123456"/);
  assert.match(await commandResult(parseCommand('/qr --size=64 ' + '中'.repeat(300))), /增大二维码尺寸/);
  for (const args of ['', '--size=2049 a', '--size=-1 a', '--format=html a', '--fg=red a', '--bg=#1234567 a', '中'.repeat(1000)]) {
    assert.equal(typeof await commandResult(parseCommand('/qr ' + args)), 'string');
  }
});

test('inbound metadata, bot filtering, deduplication and rate limits', t => {
  const { service } = fixture(t);
  assert.equal(service.ingest({ ...incoming('帮助'), senderIsBot: true }), false);
  assert.equal(service.ingest({ ...incoming('帮助', 'g', 'group'), rawEventType: 'GROUP_MESSAGE_CREATE' }), false);
  assert.equal(service.ingest({ ...incoming('帮助'), senderId: 123 }), false);
  assert.equal(service.ingest(incoming('帮助', 'x', 'c2c', 'owner', 'other')), false);
  assert.equal(service.ingest(incoming('<@!12345> IP 8.8.8.8', 'g', 'group')), true);
  assert.equal(service.ingest(incoming('IP 8.8.8.8', 'g', 'group')), false);
  for (let i = 0; i < 9; i++) assert.equal(service.ingest(incoming('帮助', 'help-' + i)), true);
  assert.equal(service.ingest(incoming('帮助', 'too-many')), false);
  assert.equal(service.ingest(incoming('我的ID', 'id', 'c2c', 'stranger')), true);
});

test('a pending image survives restart and a missing receipt retries without retaining completed content', async t => {
  const { service, bot, config, advance, now, calls } = fixture(t);
  const sendImage = bot.sendImage;
  bot.sendImage = async () => ({ message: {} });
  const message = incoming('/qr test');
  service.ingest(message);
  await service.tick();
  service.store.close();
  service.store = new Store(config, now);
  bot.sendImage = sendImage;
  await service.tick();
  assert.equal(calls.length, 0);
  advance();
  await service.tick();
  assert.equal(calls.length, 1);
  assert.deepEqual({ ...service.store.db.prepare('SELECT status, attempts, event FROM inbox').get() }, { status: 2, attempts: 2, event: '{}' });
  assert.equal(service.ingest(message), false);
  assert.throws(() => new Store({ ...config, appId: 'other-app' }), /different QQ AppID/);
});

test('failed replies stop after five attempts and unrecognized old queue entries are discarded', async t => {
  const { service, bot, advance, calls } = fixture(t);
  service.store.admit({ scope: 'c2c', sender: 'owner', targetId: 'owner', messageId: 'old', text: '博客状态' });
  await service.tick();
  assert.equal(calls.length, 0);
  bot.sendText = async () => { throw new Error('disconnected'); };
  service.ingest(incoming('帮助'));
  for (let i = 0; i < 6; i++) { await service.tick(); advance(); }
  assert.deepEqual(service.store.db.prepare('SELECT attempts FROM inbox WHERE status=3 ORDER BY attempts').all().map(row => row.attempts), [0, 5]);
});

test('commands admitted at the same millisecond retain arrival order while disconnected', async t => {
  const { service, calls } = fixture(t);
  service.connected = false;
  service.ingest(incoming('/help', 'first'));
  service.ingest(incoming('我的ID', 'second', 'group'));
  await service.tick();
  assert.equal(calls.length, 0);
  service.connected = true;
  await service.tick(); await service.tick();
  assert.deepEqual(calls.map(row => row.target.msgId), ['first', 'second']);
  assert.match(calls[0].message, /IP.*二维码/s);
  assert.match(calls[1].message, /owner.*admins/s);
});

test('real Tencent SDK routes WebSocket events and replies with text, an image and a file', async t => {
  const requests = [];
  let gateway;
  const server = createServer(async (req, res) => {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const body = chunks.length ? JSON.parse(Buffer.concat(chunks).toString()) : {};
    requests.push({ path: req.url, body, auth: req.headers.authorization });
    res.setHeader('Content-Type', 'application/json');
    if (req.url === '/app/getAppAccessToken') res.end(JSON.stringify({ access_token: 'fake-official-token', expires_in: 7200 }));
    else if (req.url === '/gateway') res.end(JSON.stringify({ url: gateway }));
    else if (req.url.endsWith('/files')) res.end(JSON.stringify({ file_info: `media-${body.file_type}`, ttl: 300 }));
    else res.end(JSON.stringify({ id: 'sdk-receipt-' + requests.length }));
  });
  const websocket = new WebSocketServer({ server });
  websocket.on('connection', socket => {
    socket.send(JSON.stringify({ op: 10, d: { heartbeat_interval: 60000 } }));
    socket.on('message', bytes => {
      const frame = JSON.parse(bytes.toString());
      if (frame.op === 2) {
        socket.send(JSON.stringify({ op: 0, t: 'READY', s: 1, d: { session_id: 'fake-session', user: { id: 'bot' } } }));
        const timestamp = new Date().toISOString();
        socket.send(JSON.stringify({ op: 0, t: 'C2C_MESSAGE_CREATE', s: 2, d: { id: 'ip', content: '/ip 8.8.8.8', author: { user_openid: 'owner' }, timestamp } }));
        socket.send(JSON.stringify({ op: 0, t: 'GROUP_AT_MESSAGE_CREATE', s: 3, d: { id: 'png', content: '二维码 你好', author: { member_openid: 'member' }, group_openid: 'admins', timestamp } }));
        socket.send(JSON.stringify({ op: 0, t: 'C2C_MESSAGE_CREATE', s: 4, d: { id: 'svg', content: '/qr --format=svg 你好', author: { user_openid: 'owner' }, timestamp } }));
      } else if (frame.op === 1) socket.send(JSON.stringify({ op: 11 }));
    });
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const url = `http://127.0.0.1:${server.address().port}`;
  gateway = url.replace('http:', 'ws:');
  const bot = new QQBot({ appId: environment.QQ_APP_ID, appSecret: environment.QQ_APP_SECRET, baseUrl: url, tokenBaseUrl: url, transport: 'websocket' });
  const { service } = fixture(t);
  service.bot = bot;
  let received = 0;
  const inbound = new Promise(resolve => { bot.on('message', (_ctx, message) => { if (service.ingest(message) && ++received === 3) resolve(); }); });
  const running = bot.start();
  t.after(async () => { bot.stop(); await running; for (const client of websocket.clients) client.terminate(); await new Promise(resolve => websocket.close(resolve)); await new Promise(resolve => server.close(resolve)); });
  await Promise.race([inbound, new Promise((_, reject) => { const timer = setTimeout(() => reject(new Error('SDK event timeout')), 5000); timer.unref(); })]);
  for (let i = 0; i < 3; i++) await service.tick();
  const reply = requests.find(row => row.body.msg_id === 'ip');
  assert.equal(reply.path, '/v2/users/owner/messages');
  assert.match(reply.body.content, /AS15169/);
  assert.equal(reply.auth, 'QQBot fake-official-token');
  const image = requests.find(row => row.path === '/v2/groups/admins/files');
  const file = requests.find(row => row.path === '/v2/users/owner/files');
  assert.equal(Buffer.from(image.body.file_data, 'base64').subarray(0, 8).toString('hex'), '89504e470d0a1a0a');
  assert.equal(file.body.file_name, 'qrcode.svg');
  assert.match(Buffer.from(file.body.file_data, 'base64').toString(), /^<svg /);
  for (const [id, target, info] of [['png', 'groups/admins', 'media-1'], ['svg', 'users/owner', 'media-4']]) {
    const sent = requests.find(row => row.body.msg_id === id);
    assert.equal(sent.path, `/v2/${target}/messages`);
    assert.equal(sent.body.media.file_info, info);
    assert.equal(sent.body.msg_type, 7);
  }
  assert.equal(requests.filter(row => row.path === '/app/getAppAccessToken').length, 1);
});
