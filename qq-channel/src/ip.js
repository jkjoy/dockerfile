import { readFileSync } from 'node:fs';
import { isIP } from 'node:net';
import { Reader } from 'mmdb-lib';
import { QQwry } from 'qqwry-lite';

const cityDB = new Reader(readFileSync(process.env.CITY_DB_PATH || new URL('../geoip/GeoLite2-City.mmdb', import.meta.url)));
const asnDB = new Reader(readFileSync(process.env.ASN_DB_PATH || new URL('../geoip/GeoLite2-ASN.mmdb', import.meta.url)));
const qqwry = new QQwry(process.env.QQWRY_PATH || new URL('../geoip/qqwry.dat', import.meta.url));
const localized = names => names?.['zh-CN'] || names?.zh || names?.en;
const providers = {
  'ZEN-ECN': '电信', CHINANET: '电信', CHINATELECOM: '电信', UNICOM: '联通', CHINA169: '联通',
  CMNET: '移动', CHINAMOBILE: '移动', ALIBABA: '阿里云', TENCENT: '腾讯云', BAIDU: '百度云',
  HUAWEI: '华为云', GOOGLE: '谷歌', AMAZON: '亚马逊', MICROSOFT: '微软', CLOUDFLARE: 'Cloudflare', AKAMAI: 'Akamai',
};

export function lookupIP(ip) {
  const version = isIP(ip);
  if (!version || ip.includes('%')) return '请输入有效的 IPv4 或 IPv6 地址，例如：IP 8.8.8.8';
  const city = cityDB.get(ip);
  const asn = asnDB.get(ip);
  const code = city?.country?.iso_code;
  const detail = version === 4 && (code === 'CN' || (!code && asn)) ? qqwry.searchIP(ip) : null;
  const parts = detail?.addr.split(/[–-]/) ?? [];
  const country = localized(city?.country?.names) || parts[0];
  const region = parts[1] || localized(city?.subdivisions?.[0]?.names);
  const town = localized(city?.city?.names) || parts[2];
  const place = [...new Set([country, region, town].filter(Boolean))].join(' ');
  const org = asn?.autonomous_system_organization;
  const isp = detail?.info || providers[org?.toUpperCase()] || org;
  const { latitude, longitude } = city?.location ?? {};
  if (!place && !asn) return `IP：${ip}\n离线数据库中没有该地址的归属地信息。`;
  return [
    `IP：${ip}`,
    `归属地：${place || '未知'}${code ? ` (${code})` : ''}`,
    isp && `运营商：${isp}`,
    asn && `ASN：AS${asn.autonomous_system_number}`,
    latitude != null && longitude != null && `参考坐标：${latitude}, ${longitude}`,
    `数据来源：${detail ? 'QQWry + ' : ''}MaxMind`,
  ].filter(Boolean).join('\n');
}
