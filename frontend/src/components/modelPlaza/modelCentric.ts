/**
 * 「模型价格」页的数据整理：把以分组为顶层的模型广场数据翻转成以模型为顶层。
 *
 * 页面只展示「你要付的价格」，不展示倍率：后端已按登录用户返回可见分组与专属倍率，
 * 这里把倍率直接乘进单价。实付口径与计费一致：
 * - token 模型：单价 × (用户专属倍率 ?? 分组倍率)；
 * - 图片 / 视频模型：开启独立倍率时改用独立倍率；
 * - 标准时段价，高峰与分时价单独列出。
 */

import { formatScaled, resolveIntervalPrices } from '@/utils/pricing'
import {
  BILLING_MODE_IMAGE,
  BILLING_MODE_TOKEN,
  BILLING_MODE_VIDEO,
  type BillingMode
} from '@/constants/channel'
import type { ModelPlazaGroup, PlazaModel, PlazaTimePricingPeriod } from '@/api/modelPlaza'

const PER_MILLION = 1_000_000
const MIN_DECIMALS = 2

export interface PlazaOffer {
  group: ModelPlazaGroup
  model: PlazaModel
  /** 实际生效倍率（内部计算用，不展示）。 */
  rate: number
  /** 当前用户有启用中的 API 密钥绑定在该分组。 */
  mine: boolean
}

export interface PlazaModelEntry {
  key: string
  name: string
  platform: string
  /** 自己在用的分组在前，其余按实付从低到高。 */
  offers: PlazaOffer[]
  /** 主行展示的报价：优先自己在用的分组，否则最便宜的分组。 */
  best: PlazaOffer
}

export interface PlazaPlatformSection {
  platform: string
  entries: PlazaModelEntry[]
}

export function plazaBillingMode(m: PlazaModel): BillingMode {
  return (m.pricing?.billing_mode || BILLING_MODE_TOKEN) as BillingMode
}

export function isTokenModel(m: PlazaModel): boolean {
  return plazaBillingMode(m) === BILLING_MODE_TOKEN
}

export function offerRate(group: ModelPlazaGroup, m: PlazaModel): number {
  const mode = plazaBillingMode(m)
  if (mode === BILLING_MODE_IMAGE && group.image_rate_independent) {
    return group.image_rate_multiplier ?? 1
  }
  if (mode === BILLING_MODE_VIDEO && group.video_rate_independent) {
    return Math.max(0, group.video_rate_multiplier ?? 1)
  }
  return group.user_rate_multiplier ?? group.rate_multiplier
}

function money(value: number | null | undefined, scale = PER_MILLION): string | null {
  return value == null ? null : formatScaled(value, scale, MIN_DECIMALS)
}

export interface TokenTier {
  /** 档位标签，如「≤200K」；单档为空串。 */
  label: string
  input: string | null
  output: string | null
  cacheRead: string | null
  cacheWrite: string | null
  /** 1 小时缓存写入价（仅区分 5m/1h 的模型）。 */
  cacheWrite1h: string | null
}

function formatTokenCount(n: number): string {
  const trim = (v: number) => String(Math.round(v * 100) / 100)
  if (n >= 1_000_000) return `${trim(n / 1_000_000)}M`
  if (n >= 1_000) return `${trim(n / 1_000)}K`
  return String(n)
}

/** token 模型的实付档位（已乘倍率，$ / 1M token）；无阶梯时只有一档。multiplier 用于分时/高峰换算。 */
export function offerTokenTiers(offer: PlazaOffer, multiplier = 1): TokenTier[] {
  const p = offer.model.pricing
  const rate = offer.rate * multiplier
  const scaled = (v: number | null | undefined) => money(v == null ? null : v * rate)
  if (!p) return [{ label: '', input: null, output: null, cacheRead: null, cacheWrite: null, cacheWrite1h: null }]
  const intervals = [...(p.intervals ?? [])].sort((a, b) => a.min_tokens - b.min_tokens)
  const sources = intervals.length ? intervals.map((iv) => resolveIntervalPrices(iv, p)) : [p]
  return sources.map((src, i) => {
    const iv = intervals[i]
    const label = !iv ? '' : iv.tier_label || (iv.max_tokens == null ? `>${formatTokenCount(iv.min_tokens)}` : `≤${formatTokenCount(iv.max_tokens)}`)
    return {
      label,
      input: scaled(src.input_price ?? p.input_price),
      output: scaled(src.output_price ?? p.output_price),
      cacheRead: scaled(src.cache_read_price ?? p.cache_read_price),
      cacheWrite: scaled(src.cache_write_price ?? p.cache_write_price),
      cacheWrite1h: scaled(src.cache_write_1h_price ?? p.cache_write_1h_price)
    }
  })
}

/** 官方参考价（不乘倍率），缺失返回 null。 */
export function offerOfficial(offer: PlazaOffer): { input: string | null; output: string | null } {
  const o = offer.model.official_pricing
  return { input: money(o?.input_price), output: money(o?.output_price) }
}

export interface RequestChip {
  label: string
  price: string
}

/** 非 token 模型的实付档位（如 1K/2K/4K、480p/720p），无档位时给单一价格。 */
export function offerRequestChips(offer: PlazaOffer): RequestChip[] {
  const p = offer.model.pricing
  const fmt = (v: number) => formatScaled(v * offer.rate, 1, MIN_DECIMALS)
  const tiers = (p?.intervals ?? []).filter((iv) => iv.per_request_price != null)
  if (tiers.length) {
    return tiers.map((iv) => ({ label: iv.tier_label ?? '', price: fmt(iv.per_request_price as number) }))
  }
  if (p?.per_request_price != null) return [{ label: '', price: fmt(p.per_request_price) }]
  return []
}

/** 非 token 模型的计价单位键（i18n）。 */
export function requestUnitKey(m: PlazaModel): string {
  switch (plazaBillingMode(m)) {
    case BILLING_MODE_IMAGE:
      return 'modelPricing.unit.image'
    case BILLING_MODE_VIDEO:
      return 'modelPricing.unit.second'
    default:
      return 'modelPricing.unit.request'
  }
}

export function offerTimePeriods(offer: PlazaOffer): PlazaTimePricingPeriod[] {
  return offer.model.time_pricing?.periods ?? []
}

/** “00:30–08:30”；整分钟省略秒。 */
export function formatTimeWindow(start: string, end: string): string {
  const clock = (v: string) => v.replace(/^(\d{2}:\d{2}):00$/, '$1')
  return `${clock(start)}–${clock(end)}`
}

/** 比较用的实付成本：token 取基础档输出价（缺失退回输入价），其余取最低档单价；无价为 +∞。 */
function offerCost(offer: PlazaOffer): number {
  const p = offer.model.pricing
  if (isTokenModel(offer.model)) {
    const first = [...(p?.intervals ?? [])].sort((a, b) => a.min_tokens - b.min_tokens)[0]
    const src = first && p ? resolveIntervalPrices(first, p) : p
    const v = src?.output_price ?? src?.input_price ?? null
    return v == null ? Number.POSITIVE_INFINITY : v * offer.rate
  }
  const prices = (p?.intervals ?? []).map((iv) => iv.per_request_price).filter((v): v is number => v != null)
  if (p?.per_request_price != null) prices.push(p.per_request_price)
  return prices.length ? Math.min(...prices) * offer.rate : Number.POSITIVE_INFINITY
}

/**
 * 翻转为按模型的条目：同平台同名模型合并；报价自己在用的分组在前，其余按实付升序。
 * 条目块内 token 模型在前、官方输出价高的在前，同价按名称降序（新版本在前）。
 */
export function buildModelEntries(groups: ModelPlazaGroup[], myGroupIds: ReadonlySet<number> = new Set()): PlazaModelEntry[] {
  const byKey = new Map<string, { name: string; platform: string; offers: PlazaOffer[] }>()
  for (const group of groups) {
    for (const model of group.models) {
      const key = `${model.platform}:${model.name}`
      let entry = byKey.get(key)
      if (!entry) {
        entry = { name: model.name, platform: model.platform, offers: [] }
        byKey.set(key, entry)
      }
      entry.offers.push({ group, model, rate: offerRate(group, model), mine: myGroupIds.has(group.id) })
    }
  }

  const entries: PlazaModelEntry[] = []
  for (const [key, entry] of byKey) {
    const offers = [...entry.offers].sort(
      (a, b) =>
        Number(b.mine) - Number(a.mine) ||
        offerCost(a) - offerCost(b) ||
        a.group.name.localeCompare(b.group.name)
    )
    entries.push({ key, name: entry.name, platform: entry.platform, offers, best: offers[0] })
  }

  return entries.sort((a, b) => {
    if (a.platform !== b.platform) return a.platform.localeCompare(b.platform)
    const ta = isTokenModel(a.best.model)
    const tb = isTokenModel(b.best.model)
    if (ta !== tb) return ta ? -1 : 1
    const pa = a.best.model.official_pricing?.output_price ?? null
    const pb = b.best.model.official_pricing?.output_price ?? null
    if (pa != null && pb != null && pa !== pb) return pb - pa
    if (pa != null && pb == null) return -1
    if (pa == null && pb != null) return 1
    return b.name.localeCompare(a.name)
  })
}

/** 按平台分块（保持块内顺序），模型多的平台在前。 */
export function groupEntriesByPlatform(entries: PlazaModelEntry[]): PlazaPlatformSection[] {
  const map = new Map<string, PlazaModelEntry[]>()
  for (const e of entries) {
    const list = map.get(e.platform) ?? []
    list.push(e)
    map.set(e.platform, list)
  }
  return [...map.entries()]
    .map(([platform, list]) => ({ platform, entries: list }))
    .sort((a, b) => b.entries.length - a.entries.length || a.platform.localeCompare(b.platform))
}

export interface ModelSeries {
  key: string
  label: string
}

const VENDOR_LABELS: Record<string, string> = {
  gpt: 'GPT',
  grok: 'Grok',
  gemini: 'Gemini',
  claude: 'Claude',
  codex: 'Codex',
  seedance: 'Seedance',
  doubao: 'Doubao'
}

/** 以主版本号区分系列的厂商。 */
const VERSION_SERIES_VENDORS = new Set(['grok'])

function capitalize(word: string): string {
  return word ? word[0].toUpperCase() + word.slice(1) : word
}

/**
 * 从模型名识别系列，用于「系列」筛选，新模型无需手工维护：
 * - Claude 取家族名：claude-opus-5-5 → Opus，claude-haiku-4-5-20251001 → Haiku；
 * - 其他厂商取版本号之后的第一个词：gpt-6.1-sol → GPT Sol，gemini-3.8-flash → Gemini Flash，
 *   gpt-image-2 → GPT Image，grok-imagine-video → Grok Imagine；
 * - 只有版本号时按主版本归类：grok-4.6 → Grok 4，gpt-5.6 → GPT 5；
 * - Grok 版本号后的词是变体而非档位，按主版本归类：grok-4.20-0309-reasoning → Grok 4。
 */
export function modelSeries(name: string): ModelSeries {
  const tokens = name.toLowerCase().split(/[-_/]/).filter(Boolean)
  const vendor = tokens[0] ?? name.toLowerCase()
  const vendorLabel = VENDOR_LABELS[vendor] ?? capitalize(vendor)
  const rest = tokens.slice(1)
  const isVersion = (tk: string) => /^\d/.test(tk) || /^v\d/.test(tk)
  // 版本号在前的厂商里，Grok 以主版本区分系列（grok-4.20-0309-reasoning → Grok 4），
  // GPT / Gemini 以版本号后的档位词区分（gpt-6.1-sol → GPT Sol）。
  const versionFirst = rest.length > 0 && isVersion(rest[0])
  const word = versionFirst && VERSION_SERIES_VENDORS.has(vendor) ? undefined : rest.find((tk) => !isVersion(tk))
  if (word) {
    const label = vendor === 'claude' ? capitalize(word) : `${vendorLabel} ${capitalize(word)}`
    return { key: `${vendor}:${word}`, label }
  }
  const major = rest.find((tk) => /^\d/.test(tk))?.split('.')[0]
  if (major) return { key: `${vendor}:v${major}`, label: `${vendorLabel} ${major}` }
  return { key: vendor, label: vendorLabel }
}
