import { DatabaseSync } from 'node:sqlite';
import { createHash } from 'node:crypto';
import { mkdirSync } from 'node:fs';
import { join } from 'node:path';

export class Store {
  constructor(config, clock = Date.now) {
    this.clock = clock;
    mkdirSync(config.dataDir, { recursive: true, mode: 0o700 });
    this.db = new DatabaseSync(join(config.dataDir, 'channel.sqlite'));
    this.db.exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;
      CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS inbox (id TEXT PRIMARY KEY, sender TEXT NOT NULL, event TEXT NOT NULL,
        status INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, next_at INTEGER NOT NULL DEFAULT 0, created INTEGER NOT NULL);
      CREATE INDEX IF NOT EXISTS inbox_pending ON inbox(status,next_at);
      CREATE INDEX IF NOT EXISTS inbox_sender ON inbox(sender,created);`);
    const previous = this.db.prepare('SELECT value FROM meta WHERE key=?').get('app_id');
    if (previous && previous.value !== config.appId) { this.db.close(); throw new Error('Data volume belongs to a different QQ AppID'); }
    this.db.prepare('INSERT OR IGNORE INTO meta(key,value) VALUES(?,?)').run('app_id', config.appId);
  }

  admit(event) {
    const id = createHash('sha256').update(JSON.stringify([event.scope, event.targetId, event.messageId])).digest('hex');
    if (this.db.prepare('SELECT 1 FROM inbox WHERE id=?').get(id)) return false;
    const count = this.db.prepare('SELECT COUNT(*) AS n FROM inbox WHERE sender=? AND created>?').get(event.sender, this.clock() - 60000).n;
    if (count >= 10 || this.db.prepare('SELECT COUNT(*) AS n FROM inbox WHERE status IN (0,1)').get().n >= 10000) return false;
    this.db.prepare('INSERT OR IGNORE INTO inbox(id,sender,event,created) VALUES(?,?,?,?)').run(id, event.sender, JSON.stringify(event), this.clock());
    return true;
  }

  prune() {
    this.db.prepare('DELETE FROM inbox WHERE status IN (2,3) AND created<?').run(this.clock() - 30 * 86400000);
  }

  close() { this.db.close(); }
}
