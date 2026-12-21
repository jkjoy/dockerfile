<script setup lang="ts">
import { computed, ref } from 'vue'
import { IconArrowDown, IconCloudDown, IconPlayerPause, IconPlayerPlay, IconRefresh, IconX } from '@tabler/icons-vue'
import { api, bytes, message, type Task } from './api'

const props = defineProps<{ tasks: Task[], ready: boolean, error: string }>()
const emit = defineEmits<{ refresh: [], browse: [] }>()
const labels = { all: '全部', running: '下载中', queued: '等待中', paused: '已暂停', completed: '已完成', failed: '失败', canceled: '已取消' }
const filter = ref<keyof typeof labels>('all')
const visible = computed(() => props.tasks.filter(t => filter.value === 'all' || t.status === filter.value))
const pending = ref(new Set<string>())
const errorText = ref('')

function progress(t: Task) {
  return t.status === 'completed' ? 100 : t.size > 0 ? Math.min(100, Math.floor(t.done * 100 / t.size)) : 0
}
async function act(task: Task, action: 'pause' | 'resume' | 'cancel' | 'retry') {
  if (action === 'cancel' && !confirm(`取消下载「${task.path}」？`)) return
  errorText.value = ''
  pending.value.add(task.id)
  try {
    await api(`tasks/${encodeURIComponent(task.id)}/${action}`, {})
    emit('refresh')
  } catch (e) { errorText.value = message(e) }
  finally { pending.value.delete(task.id) }
}
</script>

<template>
  <div class="filters" aria-label="按下载状态筛选">
    <button v-for="(label, key) in labels" :key="key" :aria-pressed="filter === key" @click="filter = key">{{ label }}<span>{{ key === 'all' ? tasks.length : tasks.filter(t => t.status === key).length }}</span></button>
  </div>
  <p class="muted hint"><IconArrowDown /> 保存至服务器 /downloads，关闭浏览器后下载继续。</p>
  <p v-if="error || errorText" role="alert">{{ error || errorText }} <button class="plain" @click="errorText = ''; emit('refresh')">刷新列表</button></p>
  <section class="listing">
    <div v-if="!ready" class="skeleton" role="status">正在读取任务…</div>
    <div v-else-if="!visible.length && !error" class="empty">
      <IconCloudDown />
      <h2>{{ tasks.length ? '没有符合条件的任务' : '还没有下载任务' }}</h2>
      <button v-if="tasks.length" class="plain" @click="filter = 'all'">查看全部任务</button>
      <button v-else class="secondary" @click="emit('browse')">浏览网盘</button>
    </div>
    <article v-for="task in visible" :key="task.id" class="task" :class="task.status">
      <div class="task-title">
        <strong :title="task.path">{{ task.path }}</strong>
        <span>{{ labels[task.status] }}</span>
      </div>
      <progress :aria-label="task.path" :value="progress(task)" max="100"></progress>
      <div class="stats">
        <span>{{ bytes(task.done) }} / {{ bytes(task.size) }}</span>
        <strong v-if="task.status === 'running'">{{ bytes(task.speed) }}/s</strong>
        <span>{{ progress(task) }}%</span>
      </div>
      <div class="actions">
        <button v-if="task.status === 'running' || task.status === 'queued'" :disabled="pending.has(task.id)" class="icon" title="暂停" :aria-label="`暂停 ${task.path}`" @click="act(task,'pause')"><IconPlayerPause /></button>
        <button v-if="task.status === 'paused'" :disabled="pending.has(task.id)" class="icon" title="继续" :aria-label="`继续 ${task.path}`" @click="act(task,'resume')"><IconPlayerPlay /></button>
        <button v-if="task.status === 'failed'" :disabled="pending.has(task.id)" class="icon" title="重试" :aria-label="`重试 ${task.path}`" @click="act(task,'retry')"><IconRefresh /></button>
        <button v-if="!['completed','canceled'].includes(task.status)" :disabled="pending.has(task.id)" class="icon danger" title="取消" :aria-label="`取消 ${task.path}`" @click="act(task,'cancel')"><IconX /></button>
      </div>
      <small v-if="task.error">{{ task.error }}</small>
    </article>
  </section>
</template>
