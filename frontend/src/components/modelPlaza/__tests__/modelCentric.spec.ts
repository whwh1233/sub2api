import { describe, expect, it } from 'vitest'
import type { ModelPlazaGroup, PlazaModel } from '@/api/modelPlaza'
import {
  buildModelEntries,
  groupEntriesByPlatform,
  offerOfficial,
  offerRequestChips,
  offerTokenTiers,
  modelSeries
} from '../modelCentric'

function group(id: number, name: string, rate: number, models: PlazaModel[], extra: Partial<ModelPlazaGroup> = {}): ModelPlazaGroup {
  return {
    id,
    name,
    description: '',
    platform: models[0]?.platform ?? 'anthropic',
    subscription_type: 'standard',
    rate_multiplier: rate,
    peak_rate_enabled: false,
    peak_start: '',
    peak_end: '',
    peak_rate_multiplier: 1,
    is_exclusive: false,
    image_rate_independent: false,
    image_rate_multiplier: 1,
    video_rate_independent: false,
    video_rate_multiplier: 1,
    long_context_pricing_enabled: true,
    models,
    ...extra
  }
}

function tokenModel(name: string, input: number, output: number, platform = 'anthropic', intervals: unknown[] = []): PlazaModel {
  return {
    name,
    platform,
    pricing: {
      billing_mode: 'token',
      input_price: input,
      output_price: output,
      cache_write_price: input * 1.25,
      cache_read_price: input * 0.1,
      image_output_price: null,
      per_request_price: null,
      intervals
    } as unknown as PlazaModel['pricing'],
    official_pricing: { input_price: input, output_price: output, cache_write_price: null, cache_read_price: null }
  }
}

describe('buildModelEntries', () => {
  it('merges a model across groups and features the cheapest group, rate folded into prices', () => {
    const groups = [
      group(1, 'Max', 1.2, [tokenModel('claude-opus', 5e-6, 25e-6)]),
      group(2, 'Kiro', 0.6, [tokenModel('claude-opus', 5e-6, 25e-6), tokenModel('claude-sonnet', 3e-6, 15e-6)]),
      group(3, 'VIP', 1.0, [tokenModel('claude-opus', 5e-6, 25e-6)], { user_rate_multiplier: 0.5 })
    ]
    const entries = buildModelEntries(groups)
    expect(entries.map((e) => e.name)).toEqual(['claude-opus', 'claude-sonnet'])

    const opus = entries[0]
    expect(opus.offers.map((o) => o.group.name)).toEqual(['VIP', 'Kiro', 'Max'])
    expect(offerTokenTiers(opus.best)).toEqual([
      { label: '', input: '$2.50', output: '$12.50', cacheRead: '$0.25', cacheWrite: '$3.125', cacheWrite1h: null }
    ])
    expect(offerOfficial(opus.best)).toEqual({ input: '$5.00', output: '$25.00' })
  })

  it('puts groups used by the user’s keys first even when cheaper groups exist', () => {
    const groups = [
      group(1, 'Max', 1.2, [tokenModel('claude-opus', 5e-6, 25e-6)]),
      group(2, 'Kiro', 0.6, [tokenModel('claude-opus', 5e-6, 25e-6)])
    ]
    const [opus] = buildModelEntries(groups, new Set([1]))
    expect(opus.best.group.name).toBe('Max')
    expect(opus.best.mine).toBe(true)
    expect(opus.offers.map((o) => o.group.name)).toEqual(['Max', 'Kiro'])
  })

  it('expands context tiers and applies time-period multipliers', () => {
    const tiered = tokenModel('gpt-x', 2e-6, 10e-6, 'openai', [
      { min_tokens: 0, max_tokens: 272000, input_price: 2e-6, output_price: 10e-6 },
      { min_tokens: 272000, max_tokens: null, input_price: 4e-6, output_price: 15e-6 }
    ])
    const [entry] = buildModelEntries([group(1, 'Pool', 0.5, [tiered])])
    const tiers = offerTokenTiers(entry.best)
    expect(tiers.map((x) => [x.label, x.input, x.output])).toEqual([
      ['≤272K', '$1.00', '$5.00'],
      ['>272K', '$2.00', '$7.50']
    ])
    expect(offerTokenTiers(entry.best, 0.5)[0].input).toBe('$0.50')
  })

  it('uses the independent video rate for per-second tiers', () => {
    const video: PlazaModel = {
      name: 'grok-imagine-video',
      platform: 'grok',
      pricing: {
        billing_mode: 'video',
        intervals: [
          { min_tokens: 0, max_tokens: null, tier_label: '480p', per_request_price: 0.1 },
          { min_tokens: 0, max_tokens: null, tier_label: '720p', per_request_price: 0.14 }
        ]
      } as unknown as PlazaModel['pricing'],
      official_pricing: null
    }
    const entries = buildModelEntries([
      group(9, 'Grok Heavy', 0.2, [video], { video_rate_independent: true, video_rate_multiplier: 0.5 })
    ])
    expect(offerRequestChips(entries[0].best)).toEqual([
      { label: '480p', price: '$0.05' },
      { label: '720p', price: '$0.07' }
    ])
  })

  it('groups entries by platform with the largest platform first', () => {
    const entries = buildModelEntries([
      group(1, 'A', 1, [tokenModel('claude-a', 1e-6, 1e-6), tokenModel('claude-b', 1e-6, 1e-6)]),
      group(2, 'G', 1, [tokenModel('gemini-a', 1e-6, 1e-6, 'gemini')])
    ])
    expect(groupEntriesByPlatform(entries).map((s) => [s.platform, s.entries.length])).toEqual([
      ['anthropic', 2],
      ['gemini', 1]
    ])
  })
})

describe('modelSeries', () => {
  it.each([
    ['claude-opus-5-5', 'Opus'],
    ['claude-opus-4-5-20251101-thinking', 'Opus'],
    ['claude-haiku-4-5-20251001', 'Haiku'],
    ['claude-fable-5-2', 'Fable'],
    ['gpt-6.1-sol', 'GPT Sol'],
    ['gpt-image-2', 'GPT Image'],
    ['gpt-5.6', 'GPT 5'],
    ['gemini-3.8-flash', 'Gemini Flash'],
    ['grok-4.6', 'Grok 4'],
    ['grok-4.20-0309-non-reasoning', 'Grok 4'],
    ['grok-4.20-multi-agent-0309', 'Grok 4'],
    ['grok-3-mini-fast', 'Grok 3'],
    ['grok-build-0.1', 'Grok Build'],
    ['gpt-5.3-codex-spark', 'GPT Codex'],
    ['grok-imagine-video-1.5', 'Grok Imagine'],
    ['seedance-2.5-720p', 'Seedance 2']
  ])('%s → %s', (name, label) => {
    expect(modelSeries(name).label).toBe(label)
  })

  it('groups versions of the same family under one key', () => {
    expect(modelSeries('claude-sonnet-5').key).toBe(modelSeries('claude-sonnet-4-6').key)
  })
})
