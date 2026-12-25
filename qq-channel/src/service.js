import { createServer } from 'node:http';
import { openid, text } from './config.js';
import { commandResult, parseCommand } from './commands.js';
import { Store } from './store.js';

export class ChannelService {
  constructor(config, bot, { clock = Date.now } = {}) {
    this.config = config;
    this.bot = bot;
    this.clock = clock;
    this.store = new Store(config, clock);
    this.connected = false;
    this.busy = false;
    this.server = createServer((req, res) => this.handleHttp(req, res));
    this.server.requestTimeout = 15000;
    this.server.headersTimeout = 10000;
    this.server.maxHeadersCount = 40;
    this.store.prune();
  }

  ingest(message) {
    const target = message?.replyTarget;
    if (!target || !['c2c', 'group'].includes(target.scope) || message.kind !== target.scope
      || typeof message.senderId !== 'string' || !openid.test(message.senderId)
      || typeof target.targetId !== 'string' || !openid.test(target.targetId) || message.senderIsBot
      || typeof message.messageId !== 'string' || !message.messageId || message.messageId.length > 512
      || typeof message.content !== 'string' || Buffer.byteLength(message.content) > 8192
      || (target.scope === 'c2c' && (message.rawEventType !== 'C2C_MESSAGE_CREATE' || target.targetId !== message.senderId))
      || (target.scope === 'group' && (message.rawEventType !== 'GROUP_AT_MESSAGE_CREATE' || target.targetId !== message.groupOpenid))) return false;
    const value = message.content.trim().replace(/^<@!?[A-Za-z0-9_-]+>\s*/, '').trim();
    if (!parseCommand(value)) return false;
    return this.store.admit({ scope: target.scope, targetId: target.targetId, sender: message.senderId, messageId: message.messageId, text: value });
  }

  handleHttp(req, res) {
    const path = req.url.split('?', 1)[0];
    res.setHeader('Content-Type', 'application/json; charset=utf-8');
    res.setHeader('Cache-Control', 'no-store');
    if (req.method !== 'GET' || !['/healthz', '/readyz'].includes(path)) {
      res.writeHead(404).end(JSON.stringify({ ok: false, error: 'not_found' }));
      return;
    }
    try {
      this.store.db.prepare('SELECT 1').get();
      const ok = path === '/healthz' || this.connected;
      res.writeHead(ok ? 200 : 503).end(JSON.stringify({ ok, connected: this.connected }));
    } catch {
      res.writeHead(503).end(JSON.stringify({ ok: false, error: 'service_unavailable' }));
    }
  }

  async tick() {
    if (this.busy || !this.connected) return;
    this.busy = true;
    try { await this.processInbox(); }
    finally { this.busy = false; }
  }

  async processInbox() {
    const db = this.store.db;
    const row = db.prepare('SELECT * FROM inbox WHERE status IN (0,1) AND next_at<=? ORDER BY created,rowid LIMIT 1').get(this.clock());
    if (!row) return;
    const event = JSON.parse(row.event);
    const parsed = parseCommand(event.text);
    let status = 3;
    if (parsed) {
      const attempts = row.attempts + 1;
      db.prepare('UPDATE inbox SET attempts=?,next_at=? WHERE id=?').run(attempts, this.clock() + 1000 * 2 ** attempts, row.id);
      try {
        const target = { scope: event.scope, targetId: event.targetId, msgId: event.messageId };
        const result = await commandResult(parsed, event);
        let receipt;
        if (typeof result === 'string') receipt = await this.bot.sendText(target, text(result));
        else if (result.format === 'svg') receipt = (await this.bot.sendFile(target, { buffer: result.buffer }, { fileName: 'qrcode.svg' })).message;
        else receipt = (await this.bot.sendImage(target, { buffer: result.buffer })).message;
        if (typeof receipt?.id !== 'string' || !receipt.id) throw new Error('missing_receipt');
        status = 2;
      } catch {
        if (attempts < 5) return;
      }
    }
    db.prepare("UPDATE inbox SET status=?,event='{}' WHERE id=?").run(status, row.id);
  }

  listen() {
    return new Promise((resolve, reject) => { this.server.once('error', reject); this.server.listen(this.config.port, this.config.host, resolve); });
  }

  startWorker() {
    this.timer = setInterval(() => this.tick().catch(() => console.error('QQ channel worker storage failure')), 250);
    this.pruneTimer = setInterval(() => { try { this.store.prune(); } catch { console.error('QQ channel retention cleanup failed'); } }, 3600000);
  }

  async close() {
    clearInterval(this.timer); clearInterval(this.pruneTimer);
    await new Promise(resolve => this.server.close(resolve));
    while (this.busy) await new Promise(resolve => setTimeout(resolve, 20));
    this.store.close();
  }
}
