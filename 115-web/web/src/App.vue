<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { IconArrowRight, IconCloudDown, IconCloudOff, IconDownload, IconEye, IconEyeOff, IconFolder, IconLogout, IconPlugConnected, IconRefresh, IconUser } from '@tabler/icons-vue'
import { api, bytes, message, type Session, type Task } from './api'
import BindPanel from './BindPanel.vue'
import Files from './Files.vue'
import Tasks from './Tasks.vue'

const session = ref<Session>()
const view = ref<'files' | 'tasks'>('files')
const username = ref('')
const password = ref('')
const reveal = ref(false)
const busy = ref(false)
const error = ref('')
const tasks = ref<Task[]>([])
const taskError = ref('')
const tasksReady = ref(false)
const running = computed(() => tasks.value.filter(t => t.status === 'running'))
const speed = computed(() => running.value.reduce((sum, t) => sum + t.speed, 0))
const notice = ref('')
let timer: number

function notify(text: string) {
  notice.value = text
  clearTimeout(timer)
  timer = window.setTimeout(() => { notice.value = '' }, 4500)
}

async function authenticate(action?: 'login' | 'logout' | 'unbind') {
  if (action === 'unbind' && !confirm('解除 115 网盘绑定？请先完成或取消未完成的下载。下次访问网盘需要重新授权。')) return
  if (action === 'logout' && !confirm('退出管理面板？此操作不会解除网盘绑定。')) return
  busy.value = true
  error.value = ''
  try {
    if (action) {
      await api(action, action === 'login' ? { username: username.value.trim(), password: password.value } : {})
      password.value = ''
      reveal.value = false
      if (action === 'logout') session.value = undefined
    }
    const info = await api<Session>('session')
    view.value = 'files'
    session.value = info
    notice.value = ''
  } catch (e) { error.value = message(e) }
  finally { busy.value = false }
}

function expire() {
  session.value = { authenticated: false, bound: false, username: '', qrEnabled: false, webQR: false }
  error.value = '登录已过期，请重新登录管理面板。'
  notice.value = ''
}

let poll: number
let request: AbortController | undefined
async function refreshTasks() {
  if (!session.value?.authenticated) return
  clearTimeout(poll)
  request?.abort()
  const controller = request = new AbortController()
  try {
    const data = await api<{tasks: Task[]}>('tasks', undefined, controller.signal)
    if (controller.signal.aborted) return
    tasks.value = data.tasks ?? []
    taskError.value = ''
  } catch (e) {
    if (!controller.signal.aborted) taskError.value = message(e)
  } finally {
    if (!controller.signal.aborted) {
      tasksReady.value = true
      poll = window.setTimeout(refreshTasks, 2000)
    }
  }
}

watch(session, info => {
  request?.abort()
  clearTimeout(poll)
  tasks.value = []
  tasksReady.value = false
  taskError.value = ''
  if (info?.authenticated) refreshTasks()
})

window.addEventListener('session-expired', expire)
onBeforeUnmount(() => {
  window.removeEventListener('session-expired', expire)
  clearTimeout(timer)
  clearTimeout(poll)
  request?.abort()
})
authenticate()
</script>

<template>
  <main v-if="!session?.authenticated" class="entry">
    <section class="login">
      <div class="brand"><i><IconCloudDown /></i>115 Web</div>
      <h1>登录管理面板</h1>
      <p class="muted">使用 115 Web 面板管理员账号登录，随后连接网盘。</p>
      <p v-if="error" role="alert">{{ error }}</p>
      <form v-if="session" @submit.prevent="authenticate('login')">
        <label>管理员账号<input v-model="username" autocomplete="username" required placeholder="输入账号" /></label>
        <label>密码<span class="field"><input v-model="password" autocomplete="current-password" :type="reveal ? 'text' : 'password'" required placeholder="输入密码" />
          <button type="button" class="icon" :aria-label="reveal ? '隐藏密码' : '显示密码'" @click="reveal = !reveal"><IconEyeOff v-if="reveal" /><IconEye v-else /></button>
        </span></label>
        <button class="primary" :disabled="busy || !username.trim() || !password">{{ busy ? '登录中…' : '登录' }} <IconArrowRight /></button>
      </form>
      <button v-else-if="error" class="secondary" @click="authenticate()"><IconRefresh /> 重试</button>
      <p v-else role="status">正在检查登录状态…</p>
    </section>
  </main>
  <div v-else class="workspace">
    <aside>
      <div class="brand"><i><IconCloudDown /></i>115 Web</div>
      <nav aria-label="主导航">
        <button :aria-current="view === 'files' ? 'page' : undefined" @click="view = 'files'"><IconFolder />我的网盘</button>
        <button :aria-current="view === 'tasks' ? 'page' : undefined" @click="view = 'tasks'"><IconDownload />下载管理 <b v-if="running.length">{{ running.length }}</b></button>
      </nav>
      <div class="transfer" v-if="running.length && !taskError"><span>服务器下载速度</span><strong>{{ bytes(speed) }}/s</strong></div>
      <div class="account">
        <span><IconUser /> <strong>{{ session.username }}</strong></span>
        <button class="icon" title="退出登录" aria-label="退出登录" :disabled="busy" @click="authenticate('logout')"><IconLogout /></button>
      </div>
    </aside>
    <main class="content">
      <header>
        <h1>{{ view === 'files' ? '我的网盘' : '下载管理' }}</h1>
        <button v-if="session.bound" :disabled="busy" class="plain" @click="authenticate('unbind')"><IconPlugConnected /> 解除绑定</button>
        <span v-else class="muted"><IconCloudOff /> 未绑定</span>
      </header>
      <p v-if="error" role="alert">{{ error }}</p>
      <BindPanel v-if="!session.bound && view === 'files'" :qr-enabled="session.qrEnabled" :web-qr="session.webQR" @bound="authenticate()" />
      <section v-if="session.bound" v-show="view === 'files'">
        <Files @added="n => { notify(n ? `已添加 ${n} 个下载任务` : '没有新增任务，已跳过重复项'); refreshTasks() }" />
      </section>
      <Tasks v-if="view === 'tasks'" :tasks="tasks" :ready="tasksReady" :error="taskError" @refresh="refreshTasks" @browse="view = 'files'" />
    </main>
    <div v-if="notice" role="status" class="toast">{{ notice }}<button v-if="view === 'files'" @click="view = 'tasks'; notice = ''">查看任务 <IconArrowRight /></button></div>
  </div>
</template>
