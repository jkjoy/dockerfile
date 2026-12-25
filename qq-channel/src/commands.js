import QRCode from 'qrcode';
import { lookupIP } from './ip.js';

const qrUsage = '用法：二维码 文本或链接\n可选参数放在内容前：--size=256 --format=png --fg=#000000 --bg=#FFFFFF';
const help = [
  'QQ 工具机器人',
  '查询 IPv4 / IPv6 归属地：IP 8.8.8.8 或 /ip 2400:3200::1',
  '生成 PNG 图片：二维码 你好 或 /qrcode 你好',
  '生成 SVG 文件：二维码 --format=svg --size=512 --fg=#123456 --bg=#FFFFFF 你好',
  '我的ID：查看 OpenID',
  '群内使用时请 @机器人。',
].join('\n');

export function parseCommand(input) {
  const value = input.trim().replace(/^\//, '');
  if (/^(?:帮助|help)$/i.test(value)) return { local: 'help' };
  if (/^(?:我的ID|id)$/i.test(value)) return { local: 'identity' };
  const ip = /^(?:ip|ip查询|查询ip)(?:\s+([\s\S]+))?$/i.exec(value);
  if (ip) return { local: 'ip', value: ip[1] ?? '' };
  const qr = /^(?:二维码|生成二维码|qrcode|qr)(?:\s+([\s\S]+))?$/i.exec(value);
  if (qr) return { local: 'qrcode', value: qr[1] ?? '' };
  return null;
}

async function generateQR(content) {
  const options = { size: '256', format: 'png', fg: '#000000', bg: '#FFFFFF' };
  while (content.startsWith('--')) {
    if (/^--\s/.test(content)) { content = content.slice(3); break; }
    const option = /^--(size|format|fg|bg)=(\S+)(?:\s+|$)/.exec(content);
    if (!option) return qrUsage;
    options[option[1]] = option[2];
    content = content.slice(option[0].length);
  }
  if (!content) return qrUsage;
  const width = Number(options.size);
  if (!/^\d+$/.test(options.size) || width < 64 || width > 2048) return '二维码尺寸应为 64 到 2048 之间的整数。';
  if (!['png', 'svg'].includes(options.format)) return '二维码格式仅支持 png 或 svg。';
  if (![options.fg, options.bg].every(color => /^#?[0-9a-f]{6}$/i.test(color))) return '颜色请使用六位十六进制值，例如 #123456。';
  const settings = { width, color: { dark: options.fg, light: options.bg }, type: options.format };
  try {
    const buffer = options.format === 'svg'
      ? Buffer.from(await QRCode.toString(content, settings))
      : await QRCode.toBuffer(content, settings);
    // The PNG renderer falls back to a larger image if the modules do not fit.
    if (options.format === 'png' && buffer.readUInt32BE(16) > width) return '内容过多，请增大二维码尺寸或缩短内容。';
    return { format: options.format, buffer };
  } catch {
    return '二维码生成失败，请缩短内容后重试。';
  }
}

export function commandResult(parsed, event) {
  switch (parsed.local) {
    case 'help': return help;
    case 'identity': return `用户 OpenID：${event.sender}` + (event.scope === 'group' ? `\n群 OpenID：${event.targetId}` : '');
    case 'ip': return lookupIP(parsed.value);
    case 'qrcode': return generateQR(parsed.value);
  }
}
