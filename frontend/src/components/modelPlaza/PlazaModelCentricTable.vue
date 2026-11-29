<template>
  <div class="space-y-8">
    <section
      v-for="section in sections"
      :key="section.platform"
      class="pricing-section"
      :style="{ '--accent': platformAccentColor(section.platform) }"
      :data-platform-section="section.platform"
    >
      <!-- 厂商块头 -->
      <header class="mb-3 flex items-center gap-3 px-1">
        <span class="accent-tile flex h-9 w-9 items-center justify-center rounded-xl">
          <PlatformIcon :platform="section.platform as GroupPlatform" size="md" />
        </span>
        <h2 class="text-lg font-semibold text-gray-900 dark:text-white">{{ platformLabel(section.platform) }}</h2>
        <span class="text-sm text-gray-400 dark:text-dark-500">{{ t('modelPricing.modelCount', { count: section.entries.length }) }}</span>
      </header>

      <div class="overflow-hidden rounded-2xl border border-gray-200/80 bg-white dark:border-dark-700/70 dark:bg-dark-800/60">
        <!-- 列名（宽屏） -->
        <div class="row-grid hidden border-b border-gray-100 px-5 py-2.5 text-xs text-gray-400 dark:border-dark-700/70 dark:text-dark-500 lg:grid">
          <span>{{ t('modelPricing.columns.model') }}</span>
          <span>{{ t('modelPricing.columns.input') }}</span>
          <span>{{ t('modelPricing.columns.output') }}</span>
          <span>{{ t('modelPricing.columns.cache') }}</span>
          <span>{{ t('modelPricing.columns.group') }}</span>
        </div>

        <article
          v-for="entry in section.entries"
          :key="entry.key"
          class="border-b border-gray-100 last:border-b-0 dark:border-dark-700/60"
          :data-model-row="entry.key"
        >
          <div class="row-grid grid gap-y-3 px-5 py-4 transition-colors hover:bg-gray-50/70 dark:hover:bg-dark-700/20">
            <!-- 模型 -->
            <div class="min-w-0 self-center">
              <div class="group/name flex min-w-0 items-center gap-1.5">
                <span class="model-name text-[15px] font-semibold leading-5 text-gray-900 dark:text-white">{{ entry.name }}</span>
                <button
                  type="button"
                  class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md text-gray-400 opacity-0 transition hover:bg-gray-100 hover:text-gray-700 focus-visible:opacity-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 group-hover/name:opacity-100 dark:hover:bg-dark-700 dark:hover:text-gray-200"
                  :aria-label="t('modelPlaza.table.copyModelId', { model: entry.name })"
                  :title="t('modelPlaza.table.copyModelId', { model: entry.name })"
                  @click="copyToClipboard(entry.name)"
                >
                  <Icon name="copy" size="sm" aria-hidden="true" />
                </button>
              </div>
              <div v-if="notes(entry.best).length" class="mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-xs text-gray-500 dark:text-dark-400">
                <span v-for="note in notes(entry.best)" :key="note">{{ note }}</span>
              </div>
            </div>

            <!-- token：输入 / 输出 / 缓存 -->
            <template v-if="isTokenModel(entry.best.model)">
              <PriceFigure
                :label="t('modelPricing.columns.input')"
                :value="baseTier(entry.best).input"
                :official="offerOfficial(entry.best).input"
              />
              <PriceFigure
                :label="t('modelPricing.columns.output')"
                :value="baseTier(entry.best).output"
                :official="offerOfficial(entry.best).output"
              />
              <div class="self-center">
                <span class="mb-0.5 block text-xs text-gray-400 dark:text-dark-500 lg:hidden">{{ t('modelPricing.columns.cache') }}</span>
                <CachePair :tier="baseTier(entry.best)" />
              </div>
            </template>

            <!-- 按次 / 按图 / 按秒 -->
            <div v-else class="col-span-3 self-center">
              <RequestChips :offer="entry.best" />
            </div>

            <!-- 分组 -->
            <div class="flex min-w-0 items-center justify-between gap-3 self-center lg:justify-start">
              <div class="min-w-0">
                <div class="truncate text-sm text-gray-700 dark:text-gray-200" :title="entry.best.group.name">{{ entry.best.group.name }}</div>
                <span v-if="entry.best.mine" class="text-xs font-medium text-primary-600 dark:text-primary-400">{{ t('modelPricing.mine') }}</span>
                <span v-else-if="entry.offers.length > 1" class="text-xs text-gray-400 dark:text-dark-500">{{ t('modelPricing.cheapest') }}</span>
              </div>
              <button
                v-if="entry.offers.length > 1"
                type="button"
                class="inline-flex shrink-0 items-center gap-1 rounded-lg border border-gray-200 px-2.5 py-1 text-xs font-medium text-gray-600 transition hover:border-gray-300 hover:text-gray-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 dark:border-dark-600 dark:text-dark-300 dark:hover:text-white lg:ml-auto"
                :aria-expanded="expanded.has(entry.key)"
                @click="toggle(entry.key)"
              >
                {{ t('modelPricing.groupsCount', { count: entry.offers.length }) }}
                <Icon
                  name="chevronDown"
                  size="xs"
                  class="h-3.5 w-3.5 transition-transform duration-200"
                  :class="{ 'rotate-180': expanded.has(entry.key) }"
                />
              </button>
              <button
                v-else-if="hasDetails(entry.best)"
                type="button"
                class="inline-flex shrink-0 items-center gap-1 rounded-lg border border-gray-200 px-2.5 py-1 text-xs font-medium text-gray-600 transition hover:border-gray-300 hover:text-gray-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 dark:border-dark-600 dark:text-dark-300 dark:hover:text-white lg:ml-auto"
                :aria-expanded="expanded.has(entry.key)"
                @click="toggle(entry.key)"
              >
                {{ t('modelPricing.details') }}
                <Icon
                  name="chevronDown"
                  size="xs"
                  class="h-3.5 w-3.5 transition-transform duration-200"
                  :class="{ 'rotate-180': expanded.has(entry.key) }"
                />
              </button>
            </div>
          </div>

          <!-- 展开：每个分组的完整价格（含阶梯、分时、高峰） -->
          <div
            v-if="expanded.has(entry.key)"
            class="border-t border-gray-100 bg-gray-50/80 px-5 py-2 dark:border-dark-700/60 dark:bg-dark-900/40"
          >
            <div
              v-for="offer in entry.offers"
              :key="offer.group.id"
              class="border-b border-dashed border-gray-200 py-3 last:border-b-0 dark:border-dark-700"
            >
              <div class="mb-1.5 flex items-center gap-1.5 text-sm font-medium text-gray-800 dark:text-gray-100">
                {{ offer.group.name }}
                <span
                  v-if="offer.mine"
                  class="rounded-full bg-primary-50 px-2 py-0.5 text-[11px] font-medium text-primary-700 dark:bg-primary-900/30 dark:text-primary-300"
                >{{ t('modelPricing.mine') }}</span>
                <span
                  v-if="offer.group.is_exclusive"
                  class="rounded-full bg-gray-100 px-2 py-0.5 text-[11px] text-gray-500 dark:bg-dark-700 dark:text-dark-300"
                >{{ t('modelPlaza.badges.exclusive') }}</span>
              </div>

              <template v-if="isTokenModel(offer.model)">
                <div
                  v-for="(tier, idx) in offerTokenTiers(offer)"
                  :key="idx"
                  class="detail-grid grid items-baseline gap-x-4 py-0.5 text-sm tabular-nums"
                >
                  <span class="text-xs text-gray-500 dark:text-dark-400">{{ tier.label ? t('modelPricing.tierContext', { tier: tier.label }) : t('modelPricing.standard') }}</span>
                  <span class="text-gray-900 dark:text-gray-100"><span class="mr-1 text-xs text-gray-400 lg:hidden">{{ t('modelPricing.inShort') }}</span>{{ tier.input ?? '-' }}</span>
                  <span class="text-gray-900 dark:text-gray-100"><span class="mr-1 text-xs text-gray-400 lg:hidden">{{ t('modelPricing.outShort') }}</span>{{ tier.output ?? '-' }}</span>
                  <CachePair :tier="tier" compact />
                </div>
                <div
                  v-for="period in offerTimePeriods(offer)"
                  :key="`${period.start_time}-${period.end_time}`"
                  class="detail-grid grid items-baseline gap-x-4 py-0.5 text-sm tabular-nums"
                >
                  <span class="text-xs text-amber-700 dark:text-amber-300">
                    {{ offer.model.time_pricing?.weekdays_only ? t('modelPricing.weekdays') : '' }}{{ formatTimeWindow(period.start_time, period.end_time) }}
                  </span>
                  <span class="text-gray-900 dark:text-gray-100"><span class="mr-1 text-xs text-gray-400 lg:hidden">{{ t('modelPricing.inShort') }}</span>{{ offerTokenTiers(offer, period.multiplier)[0].input ?? '-' }}</span>
                  <span class="text-gray-900 dark:text-gray-100"><span class="mr-1 text-xs text-gray-400 lg:hidden">{{ t('modelPricing.outShort') }}</span>{{ offerTokenTiers(offer, period.multiplier)[0].output ?? '-' }}</span>
                  <CachePair :tier="offerTokenTiers(offer, period.multiplier)[0]" compact />
                </div>
              </template>
              <RequestChips v-else :offer="offer" />

              <p v-if="offer.group.peak_rate_enabled" class="mt-1 text-xs text-amber-700 dark:text-amber-300">
                {{ t('modelPricing.peakNote', { window: formatTimeWindow(offer.group.peak_start, offer.group.peak_end), multiplier: offer.group.peak_rate_multiplier }) }}
              </p>
            </div>
          </div>
        </article>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, defineComponent, h, ref, type PropType } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import { useClipboard } from '@/composables/useClipboard'
import { platformAccentColor, platformLabel } from '@/utils/platformColors'
import type { GroupPlatform } from '@/types'
import type { ModelPlazaGroup } from '@/api/modelPlaza'
import {
  buildModelEntries,
  formatTimeWindow,
  groupEntriesByPlatform,
  isTokenModel,
  offerOfficial,
  offerRequestChips,
  offerTimePeriods,
  offerTokenTiers,
  plazaBillingMode,
  requestUnitKey,
  type PlazaOffer,
  type TokenTier
} from './modelCentric'
import { BILLING_MODE_IMAGE, BILLING_MODE_VIDEO } from '@/constants/channel'

const props = defineProps<{
  groups: ModelPlazaGroup[]
  /** 当前用户启用中的密钥所绑定的分组。 */
  myGroupIds?: ReadonlySet<number>
}>()

const { t } = useI18n()
const { copyToClipboard } = useClipboard()

const sections = computed(() => groupEntriesByPlatform(buildModelEntries(props.groups, props.myGroupIds)))

const expanded = ref(new Set<string>())
function toggle(key: string) {
  const next = new Set(expanded.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  expanded.value = next
}

function baseTier(offer: PlazaOffer): TokenTier {
  return offerTokenTiers(offer)[0]
}

function hasDetails(offer: PlazaOffer): boolean {
  return offerTokenTiers(offer).length > 1 || offerTimePeriods(offer).length > 0 || offer.group.peak_rate_enabled
}

/** 模型名下方的简短说明：计费方式、阶梯、分时、高峰。 */
function notes(offer: PlazaOffer): string[] {
  const out: string[] = []
  const mode = plazaBillingMode(offer.model)
  if (mode === BILLING_MODE_VIDEO) out.push(t('modelPricing.billing.video'))
  else if (mode === BILLING_MODE_IMAGE) out.push(t('modelPricing.billing.image'))
  else if (!isTokenModel(offer.model)) out.push(t('modelPricing.billing.request'))
  const tiers = offerTokenTiers(offer)
  if (isTokenModel(offer.model) && tiers.length > 1) out.push(t('modelPricing.tieredNote', { count: tiers.length }))
  if (offerTimePeriods(offer).length) out.push(t('modelPricing.timePricedNote'))
  if (offer.group.peak_rate_enabled) out.push(t('modelPricing.peakShort'))
  return out
}

/** 实付价（大）+ 官方价（小）。官方价与实付相同时不重复展示。 */
const PriceFigure = defineComponent({
  props: {
    label: { type: String, required: true },
    value: { type: String as PropType<string | null>, default: null },
    official: { type: String as PropType<string | null>, default: null }
  },
  setup(p) {
    return () =>
      h('div', { class: 'self-center' }, [
        h('span', { class: 'mb-0.5 block text-xs text-gray-400 dark:text-dark-500 lg:hidden' }, p.label),
        h('div', { class: 'text-lg font-semibold leading-6 tracking-tight text-gray-900 tabular-nums dark:text-white' }, p.value ?? '-'),
        p.official && p.official !== p.value
          ? h('div', { class: 'text-xs text-gray-400 tabular-nums dark:text-dark-500' }, t('modelPricing.official', { price: p.official }))
          : null
      ])
  }
})

/** 缓存读取 / 写入价；1 小时写入价存在时附在写入后。 */
const CachePair = defineComponent({
  props: {
    tier: { type: Object as PropType<TokenTier>, required: true },
    compact: { type: Boolean, default: false }
  },
  setup(p) {
    return () => {
      const { cacheRead, cacheWrite, cacheWrite1h } = p.tier
      if (cacheRead == null && cacheWrite == null) {
        return h('span', { class: 'text-sm text-gray-300 dark:text-dark-600' }, '-')
      }
      const muted = 'inline-block w-7 text-xs text-gray-400 dark:text-dark-500'
      const value = p.compact ? 'text-gray-900 dark:text-gray-100' : 'text-gray-700 dark:text-gray-200'
      const lines = []
      if (cacheRead != null) {
        lines.push(h('div', { class: 'whitespace-nowrap' }, [
          h('span', { class: muted }, t('modelPricing.readShort')),
          h('span', { class: value }, cacheRead)
        ]))
      }
      if (cacheWrite != null) {
        // 1 小时写入价与 5 分钟相同时不重复展示。
        const show1h = cacheWrite1h != null && cacheWrite1h !== cacheWrite
        lines.push(h('div', null, [
          h('span', { class: 'whitespace-nowrap' }, [
            h('span', { class: muted }, t('modelPricing.writeShort')),
            h('span', { class: value }, cacheWrite)
          ]),
          // 窄屏换到下一行（与价格对齐），宽屏跟在写入价后。
          show1h
            ? h('span', { class: 'block whitespace-nowrap pl-7 text-xs text-gray-400 dark:text-dark-500 lg:ml-1.5 lg:inline lg:pl-0' }, t('modelPricing.write1h', { price: cacheWrite1h }))
            : null
        ]))
      }
      // 明细行横排节省高度；主行两行纵排，与输入/输出的「价格 + 官方价」两行对齐。
      return p.compact
        ? h('div', { class: 'flex flex-wrap gap-x-4 text-sm tabular-nums' }, lines)
        : h('div', { class: 'space-y-0.5 text-sm leading-5 tabular-nums' }, lines)
    }
  }
})

/** 非 token 模型的档位价芯片。 */
const RequestChips = defineComponent({
  props: {
    offer: { type: Object as PropType<PlazaOffer>, required: true }
  },
  setup(p) {
    return () => {
      const chips = offerRequestChips(p.offer)
      if (!chips.length) return h('span', { class: 'text-sm text-gray-300 dark:text-dark-600' }, '-')
      const unit = t(requestUnitKey(p.offer.model))
      return h(
        'div',
        { class: 'flex flex-wrap gap-2' },
        chips.map((c) =>
          h('span', { class: 'inline-flex items-baseline gap-1.5 rounded-lg bg-gray-100 px-2.5 py-1 tabular-nums dark:bg-dark-700/60' }, [
            c.label ? h('span', { class: 'text-xs text-gray-500 dark:text-dark-400' }, c.label) : null,
            h('span', { class: 'text-base font-semibold text-gray-900 dark:text-white' }, c.price),
            h('span', { class: 'text-xs text-gray-400 dark:text-dark-500' }, unit)
          ])
        )
      )
    }
  }
})
</script>

<style scoped>
/* 主行、列名与展开明细共用同一套列，价格上下对齐 */
.pricing-section {
  --pricing-cols: minmax(0, 1.75fr) minmax(0, 1fr) minmax(0, 1fr) minmax(0, 1.45fr) minmax(0, 1.9fr);
}

.model-name {
  overflow-wrap: anywhere;
}

.accent-tile {
  color: var(--accent);
  background-color: color-mix(in srgb, var(--accent) 12%, transparent);
}

/* 窄屏：模型名独占一行，三个价格并排，分组独占一行 */
.row-grid {
  grid-template-columns: repeat(3, minmax(0, 1fr));
  column-gap: 1rem;
}
.row-grid > :first-child,
.row-grid > :last-child {
  grid-column: 1 / -1;
}

@media (min-width: 1024px) {
  .row-grid {
    grid-template-columns: var(--pricing-cols);
    column-gap: 1.25rem;
  }
  .row-grid > :first-child,
  .row-grid > :last-child {
    grid-column: auto;
  }
}

.detail-grid {
  grid-template-columns: minmax(0, 1fr) repeat(2, minmax(0, 1fr));
}
.detail-grid > :last-child {
  grid-column: 1 / -1;
}

@media (min-width: 1024px) {
  .detail-grid {
    grid-template-columns: var(--pricing-cols);
    column-gap: 1.25rem;
  }
  .detail-grid > :last-child {
    grid-column: auto;
  }
}
</style>
