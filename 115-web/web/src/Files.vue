<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { IconChevronLeft, IconChevronRight, IconDownload, IconFile, IconFileMusic, IconFileText, IconFileTypeZip, IconFolderFilled, IconFolderOpen, IconMovie, IconPhoto, IconRefresh, IconSearch } from '@tabler/icons-vue'
import { api, bytes, message, type Entry } from './api'

const emit = defineEmits<{ added: [count: number] }>()
const crumbs = ref([{ id: '0', name: '全部文件' }])
const query = ref('')
const items = ref<Entry[]>([])
const selected = ref<Entry[]>([])
const limit = 100
const offset = ref(0)
const total = ref(0)
const loading = ref(false)
const adding = ref(false)
const error = ref('')
const addError = ref('')
const controller = new AbortController()
const visible = computed(() => items.value.filter(item => item.name.toLowerCase().includes(query.value.trim().toLowerCase())))
const allChecked = computed(() => !!visible.value.length && visible.value.every(item => selected.value.includes(item)))
const partlyChecked = computed(() => !allChecked.value && visible.value.some(item => selected.value.includes(item)))

function toggleAll() {
  selected.value = allChecked.value ? selected.value.filter(item => !visible.value.includes(item)) : [...new Set([...selected.value, ...visible.value])]
}
function fileIcon(item: Entry) {
  if (item.dir) return IconFolderFilled
  if (/\.(mp4|mkv|avi|mov|ts|webm)$/i.test(item.name)) return IconMovie
  if (/\.(mp3|wav|flac|aac|m4a)$/i.test(item.name)) return IconFileMusic
  if (/\.(jpg|jpeg|png|gif|webp|avif)$/i.test(item.name)) return IconPhoto
  if (/\.(zip|rar|7z|tar|gz)$/i.test(item.name)) return IconFileTypeZip
  if (/\.(txt|pdf|md|docx?)$/i.test(item.name)) return IconFileText
  return IconFile
}
async function load(path = crumbs.value, start = offset.value) {
  if (loading.value || adding.value) return
  loading.value = true
  error.value = ''
  addError.value = ''
  selected.value = []
  query.value = ''
  items.value = []
  crumbs.value = path
  offset.value = start
  const params = new URLSearchParams({ folder: path.at(-1)!.id, offset: String(start), limit: String(limit) })
  try {
    const data = await api<{items: Entry[], total: number}>(`files?${params}`, undefined, controller.signal)
    items.value = data.items ?? []
    total.value = data.total
  } catch (e) { error.value = message(e) }
  finally { loading.value = false }
}
async function add(items: Entry[]) {
  if (adding.value || !items.length) return
  if (items.some(item => item.dir) && !confirm(`下载选中的 ${items.length} 项到服务器？文件夹将包含所有子目录，已有文件和重复任务会自动跳过。`)) return
  adding.value = true
  addError.value = ''
  try {
    const { added } = await api<{added: number}>('tasks', { folder: crumbs.value.at(-1)!.id, items })
    selected.value = selected.value.filter(item => !items.includes(item))
    emit('added', added)
  } catch (e) { addError.value = message(e) }
  finally { adding.value = false }
}
load()
onBeforeUnmount(() => controller.abort())
</script>

<template>
  <div class="toolbar">
    <button class="primary" :disabled="!selected.length || adding" @click="add(selected)"><IconDownload /> {{ adding ? '添加中…' : '下载到服务器' }}{{ selected.length ? ` (${selected.length})` : '' }}</button>
    <button v-if="selected.length" class="plain" :disabled="adding" @click="selected = []">清空选择</button>
    <label class="search"><IconSearch /><input v-model="query" type="search" aria-label="筛选本页文件" placeholder="筛选本页文件" :disabled="loading || adding" /></label>
    <button class="icon" :disabled="loading || adding" title="刷新当前页" aria-label="刷新当前页" @click="load()"><IconRefresh /></button>
  </div>
  <nav class="crumbs" aria-label="目录路径">
    <template v-for="(crumb, index) in crumbs" :key="crumb.id">
      <IconChevronRight v-if="index" />
      <button :title="crumb.name" :disabled="index === crumbs.length - 1 || adding || loading" @click="load(crumbs.slice(0, index+1), 0)">{{ crumb.name }}</button>
    </template>
  </nav>
  <p v-if="addError" role="alert">{{ addError }}</p>
  <section class="listing" :aria-busy="loading">
    <div class="file-row table-head">
      <input type="checkbox" aria-label="全选筛选结果" :checked="allChecked" :indeterminate.prop="partlyChecked" :disabled="!visible.length || adding" @change="toggleAll" />
      <span>文件名</span><span>大小</span><span>操作</span>
    </div>
    <div v-if="loading" class="skeleton" role="status">正在读取目录…</div>
    <div v-else-if="error" class="empty"><p role="alert">{{ error }}</p><button class="secondary" @click="load()">重新加载</button></div>
    <div v-else-if="!visible.length" class="empty">
      <IconFolderOpen /><h2>{{ query ? '本页没有匹配的文件' : '当前目录为空' }}</h2>
      <button v-if="query" class="plain" @click="query = ''">清除筛选</button>
      <button v-else-if="crumbs.length > 1" class="plain" @click="load(crumbs.slice(0,-1), 0)">返回上一级</button>
    </div>
    <div v-for="(item, index) in visible" :key="`${item.dir}:${item.id}`" class="file-row" :class="{ checked: selected.includes(item) }">
      <input :id="`file-${index}`" v-model="selected" type="checkbox" :value="item" :disabled="adding" :aria-label="`选择 ${item.name}`" />
      <div class="filename">
        <component :is="fileIcon(item)" :class="{folder: item.dir}" />
        <button v-if="item.dir" :disabled="adding" :title="item.name" @click="load([...crumbs,{id: item.id, name: item.name}], 0)">{{ item.name }}</button>
        <label v-else :for="`file-${index}`" :title="item.name">{{ item.name }}</label>
      </div>
      <span class="muted size">{{ item.dir ? '文件夹' : bytes(item.size) }}</span>
      <button class="icon" :disabled="adding" :aria-label="`下载 ${item.name} 到服务器`" title="下载到服务器" @click="add([item])"><IconDownload /></button>
    </div>
  </section>
  <footer v-if="!loading && !error">
    <span>{{ query ? `本页匹配 ${visible.length} 项` : `共 ${total} 项` }}</span>
    <div v-if="total > limit || offset" class="pagination">
      <button class="icon" :disabled="!offset || adding" aria-label="上一页" @click="load(crumbs, offset-limit)"><IconChevronLeft /></button>
      {{ offset / limit + 1 }} / {{ Math.max(1, Math.ceil(total / limit)) }}
      <button class="icon" :disabled="offset+limit >= total || adding" aria-label="下一页" @click="load(crumbs, offset+limit)"><IconChevronRight /></button>
    </div>
  </footer>
</template>
