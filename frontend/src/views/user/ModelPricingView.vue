<template>
  <AppLayout>
    <div class="mx-auto max-w-6xl space-y-6">
      <!-- 筛选：厂商 + 搜索 -->
      <div class="flex flex-wrap items-center gap-3">
        <div class="flex flex-wrap items-center gap-1.5" role="group" :aria-label="t('modelPlaza.filters.platformLabel')">
          <button
            v-for="opt in platformOptions"
            :key="opt.value"
            type="button"
            :data-platform="opt.value"
            :aria-pressed="platform === opt.value"
            class="inline-flex items-center gap-1.5 rounded-full px-3.5 py-1.5 text-sm transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"
            :class="platform === opt.value
              ? 'bg-gray-900 text-white dark:bg-white dark:text-gray-900'
              : 'bg-white text-gray-600 ring-1 ring-inset ring-gray-200 hover:text-gray-900 hover:ring-gray-300 dark:bg-dark-800 dark:text-dark-300 dark:ring-dark-700 dark:hover:text-white'"
            @click="selectPlatform(opt.value)"
          >
            {{ opt.label }}
            <span class="text-xs opacity-60">{{ opt.count }}</span>
          </button>
        </div>
        <label class="relative ml-auto w-full sm:w-72">
          <span class="sr-only">{{ t('modelPlaza.filters.searchPlaceholder') }}</span>
          <Icon name="search" size="sm" class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-gray-400" />
          <input
            v-model="search"
            type="search"
            class="input w-full rounded-full pl-9 text-sm"
            :placeholder="t('modelPlaza.filters.searchPlaceholder')"
          />
        </label>
      </div>

      <!-- 系列：随厂商筛选联动 -->
      <div
        v-if="seriesOptions.length > 2"
        class="-mt-2 flex flex-wrap items-center gap-1.5"
        role="group"
        :aria-label="t('modelPricing.seriesLabel')"
      >
        <span class="mr-1 text-xs text-gray-400 dark:text-dark-500">{{ t('modelPricing.seriesLabel') }}</span>
        <button
          v-for="opt in seriesOptions"
          :key="opt.value"
          type="button"
          :data-series="opt.value"
          :aria-pressed="series === opt.value"
          class="rounded-lg px-2.5 py-1 text-xs transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"
          :class="series === opt.value
            ? 'bg-primary-50 font-medium text-primary-700 dark:bg-primary-900/30 dark:text-primary-300'
            : 'text-gray-500 hover:bg-gray-100 hover:text-gray-900 dark:text-dark-400 dark:hover:bg-dark-800 dark:hover:text-white'"
          @click="series = opt.value"
        >
          {{ opt.label }}
          <span class="ml-0.5 opacity-60">{{ opt.count }}</span>
        </button>
      </div>

      <div
        v-if="descriptionHtml"
        class="plaza-description rounded-2xl border border-gray-200/80 bg-white px-5 py-4 text-sm dark:border-dark-700/70 dark:bg-dark-800/60"
        v-html="descriptionHtml"
      ></div>

      <div v-if="loading" class="flex min-h-[240px] items-center justify-center">
        <div class="h-8 w-8 animate-spin rounded-full border-2 border-primary-600/25 border-t-primary-600 dark:border-primary-400/25 dark:border-t-primary-400"></div>
      </div>
      <div
        v-else-if="loadFailed"
        class="rounded-2xl border border-red-200 bg-red-50 px-5 py-8 text-center text-sm text-red-600 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300"
      >
        {{ t('modelPricing.loadFailed') }}
      </div>
      <template v-else>
        <PlazaModelCentricTable
          v-if="filteredGroups.some((g) => g.models.length)"
          :groups="filteredGroups"
          :my-group-ids="myGroupIds"
        />
        <div
          v-else
          class="rounded-2xl border border-dashed border-gray-300 px-5 py-12 text-center text-sm text-gray-500 dark:border-dark-600 dark:text-dark-400"
        >
          {{ search.trim() ? t('modelPricing.noMatch', { query: search.trim() }) : t('modelPricing.empty') }}
        </div>

        <p class="text-xs leading-5 text-gray-400 dark:text-dark-500">{{ t('modelPricing.footnote') }}</p>
      </template>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import PlazaModelCentricTable from '@/components/modelPlaza/PlazaModelCentricTable.vue'
import { getModelPlaza, type ModelPlazaResponse } from '@/api/modelPlaza'
import { list as listKeys } from '@/api/keys'
import { platformLabel } from '@/utils/platformColors'
import { modelSeries } from '@/components/modelPlaza/modelCentric'

const { t } = useI18n()

const data = ref<ModelPlazaResponse | null>(null)
const loading = ref(true)
const loadFailed = ref(false)
const myGroupIds = ref<ReadonlySet<number>>(new Set())

const platform = ref('all')
const series = ref('all')
const search = ref('')

function selectPlatform(value: string) {
  platform.value = value
  series.value = 'all'
}

const descriptionHtml = computed(() => {
  const md = data.value?.description?.trim()
  if (!md) return ''
  return DOMPurify.sanitize(marked.parse(md) as string)
})

/** 厂商选项：按去重后的模型数计数。 */
const platformOptions = computed(() => {
  const models = new Map<string, Set<string>>()
  for (const g of data.value?.groups ?? []) {
    for (const m of g.models) {
      if (!m.platform) continue
      const set = models.get(m.platform) ?? new Set<string>()
      set.add(m.name)
      models.set(m.platform, set)
    }
  }
  const total = [...models.values()].reduce((n, s) => n + s.size, 0)
  return [
    { value: 'all', label: t('modelPlaza.filters.all'), count: total },
    ...[...models.entries()]
      .sort((a, b) => b[1].size - a[1].size || a[0].localeCompare(b[0]))
      .map(([value, set]) => ({ value, label: platformLabel(value), count: set.size }))
  ]
})

/** 系列选项：当前厂商下按去重模型数计数，多的在前。 */
const seriesOptions = computed(() => {
  const models = new Map<string, { label: string; names: Set<string> }>()
  for (const g of data.value?.groups ?? []) {
    for (const m of g.models) {
      if (platform.value !== 'all' && m.platform !== platform.value) continue
      const s = modelSeries(m.name)
      const item = models.get(s.key) ?? { label: s.label, names: new Set<string>() }
      item.names.add(m.name)
      models.set(s.key, item)
    }
  }
  const total = [...models.values()].reduce((n, s) => n + s.names.size, 0)
  return [
    { value: 'all', label: t('modelPlaza.filters.all'), count: total },
    ...[...models.entries()]
      .sort((a, b) => b[1].names.size - a[1].names.size || a[1].label.localeCompare(b[1].label))
      .map(([value, item]) => ({ value, label: item.label, count: item.names.size }))
  ]
})

const filteredGroups = computed(() => {
  const q = search.value.trim().toLowerCase()
  return (data.value?.groups ?? []).map((g) => ({
    ...g,
    models: g.models.filter(
      (m) =>
        (platform.value === 'all' || m.platform === platform.value) &&
        (series.value === 'all' || modelSeries(m.name).key === series.value) &&
        (!q || m.name.toLowerCase().includes(q))
    )
  }))
})

/** 读取用户启用中的密钥所绑定的分组，用于标注「你在用」；失败不影响价格展示。 */
async function loadMyGroups() {
  try {
    const res = await listKeys(1, 100, { status: 'active' })
    myGroupIds.value = new Set(res.items.map((k) => k.group_id).filter((id): id is number => id != null))
  } catch {
    myGroupIds.value = new Set()
  }
}

onMounted(async () => {
  void loadMyGroups()
  try {
    data.value = await getModelPlaza()
  } catch {
    loadFailed.value = true
  } finally {
    loading.value = false
  }
})
</script>

<style scoped>
.plaza-description {
  line-height: 1.7;
  overflow-wrap: anywhere;
}
</style>
