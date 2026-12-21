<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { IconCheck, IconKey, IconQrcode, IconRefresh } from '@tabler/icons-vue'
import { api, message } from './api'

const props = defineProps<{ qrEnabled: boolean, webQr: boolean }>()
const emit = defineEmits<{ bound: [] }>()
const qr = ref(props.qrEnabled)
const token = ref('')
const image = ref('')
const busy = ref(false)
const error = ref('')
type Status = 'waiting' | 'scanned' | 'bound' | 'expired'
const status = ref<Status>('waiting')
let timer: number
let controller: AbortController | undefined

function stop() {
  clearTimeout(timer)
  controller?.abort()
}
async function start(useQr: boolean) {
  stop()
  qr.value = useQr
  error.value = ''
  image.value = ''
  status.value = 'waiting'
  if (!useQr) return
  controller = new AbortController()
  const { signal } = controller
  try {
    const result = await api<{image: string}>('qr/start', {}, signal)
    if (!result.image.startsWith('data:image/')) throw new Error('二维码获取失败，请刷新。')
    if (signal.aborted) return
    image.value = result.image
    async function check() {
      try {
        const result = await api<{status: Status}>('qr/poll', {}, signal)
        if (signal.aborted) return
        status.value = result.status
        if (status.value === 'bound') emit('bound')
        else if (status.value !== 'expired') timer = window.setTimeout(check, 2000)
      } catch (e) { if (!signal.aborted) error.value = message(e) }
    }
    timer = window.setTimeout(check, 2000)
  } catch (e) { if (!signal.aborted) error.value = message(e) }
}
async function bind() {
  busy.value = true
  error.value = ''
  try {
    await api('bind', { refreshToken: token.value.trim() })
    token.value = ''
    emit('bound')
  } catch (e) { error.value = message(e) }
  finally { busy.value = false }
}
if (props.qrEnabled) start(true)
onBeforeUnmount(stop)
</script>

<template>
  <section class="binding">
    <h2>连接 115 网盘</h2>
    <p class="muted">绑定后，即可浏览文件并下载到服务器。</p>
    <div v-if="qrEnabled" class="tabs">
      <button :aria-pressed="qr" :disabled="busy" @click="!qr && start(true)"><IconQrcode /> {{ webQr ? '网页扫码' : '开放平台扫码' }}</button>
      <button :aria-pressed="!qr" @click="qr && start(false)"><IconKey /> 令牌授权</button>
    </div>
    <section v-if="qr" class="qr">
      <p v-if="webQr" class="muted">通过第三方 115driver 登录。确认后可能会让其他 115 网页会话下线。仅在信任此服务器时扫码。</p>
      <div class="code">
        <img v-if="image && !error && status === 'waiting'" :src="image" alt="115 网盘授权二维码" />
        <IconCheck v-else-if="status === 'scanned' || status === 'bound'" />
        <IconQrcode v-else />
      </div>
      <div role="status">
        <template v-if="status === 'expired'">二维码已过期</template>
        <template v-else-if="status === 'scanned'">已扫码，请在手机上确认授权</template>
        <template v-else-if="status === 'bound'">授权成功</template>
        <template v-else-if="!error">{{ image ? '请使用 115 生活 App 扫码' : '正在获取二维码…' }}</template>
      </div>
      <button class="plain" @click="start(true)"><IconRefresh /> 刷新二维码</button>
    </section>
    <form v-else @submit.prevent="bind">
      <label>115 刷新令牌<input v-model="token" type="password" autocomplete="off" spellcheck="false" placeholder="粘贴 115 开放平台 Refresh Token" aria-describedby="token-hint" required /></label>
      <span id="token-hint" class="muted">115 刷新令牌会轮换，请勿与其他应用共用。</span>
      <button class="primary" :disabled="busy || !token.trim()">{{ busy ? '正在验证…' : '绑定网盘' }}</button>
    </form>
    <p v-if="error" role="alert">{{ error }}</p>
  </section>
</template>
