import { resolve } from 'node:path';

export const openid = /^[A-Za-z0-9_-]{1,128}$/;

export function settings(env = process.env) {
  if (!/^\d{1,32}$/.test(env.QQ_APP_ID ?? '') || !env.QQ_APP_SECRET) throw new Error('QQ credentials required');
  const port = Number(env.BOT_PORT ?? 8080);
  if (!Number.isInteger(port) || port < 0 || port > 65535) throw new Error('Invalid BOT_PORT');
  return {
    appId: env.QQ_APP_ID, appSecret: env.QQ_APP_SECRET,
    dataDir: resolve(env.BOT_DATA_DIR || './data'), host: env.BOT_HOST || '127.0.0.1', port,
  };
}

export function text(value, max = 1800) {
  let output = String(value).replace(/<[^>]*>/g, '').replace(/[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]/g, '').trim();
  if (Buffer.byteLength(output) <= max) return output;
  let bytes = 0;
  output = Array.from(output).filter(char => (bytes += Buffer.byteLength(char)) <= max - 3).join('');
  return output + '…';
}
