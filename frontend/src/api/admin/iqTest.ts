import { apiClient } from '../client'

export interface IQTestConfig {
  enabled: boolean
  group_id: number
  group_name: string
  model: string
  prompt: string
  interval_seconds: number
  updated_at: string
}

export interface IQTestStatusSummary {
  config: IQTestConfig
  running: boolean
  last_run_at?: string | null
  next_run_at?: string | null
  total_24h: number
  success_24h: number
  failed_24h: number
  with_svg_24h: number
  account_count: number
  resolved_group: string
}

export interface IQTestRun {
  id: number
  group_id: number
  group_name: string
  account_id: number
  account_name: string
  model: string
  response_model: string
  prompt: string
  status: 'running' | 'success' | 'failed'
  duration_ms: number
  raw_output?: string
  extracted_html?: string
  extracted_svg?: string
  has_svg: boolean
  has_animation: boolean
  error_message?: string
  trigger_source: 'scheduled' | 'manual'
  created_at: string
  completed_at?: string | null
}

export async function getState(): Promise<IQTestStatusSummary> {
  const { data } = await apiClient.get<IQTestStatusSummary>('/admin/iq-test/state')
  return data
}

export async function updateConfig(payload: {
  enabled?: boolean
  interval_seconds?: number
}): Promise<IQTestConfig> {
  const { data } = await apiClient.put<IQTestConfig>('/admin/iq-test/config', payload)
  return data
}

export async function listRuns(params?: { limit?: number; hours?: number }): Promise<IQTestRun[]> {
  const { data } = await apiClient.get<IQTestRun[]>('/admin/iq-test/runs', { params })
  return data ?? []
}

export async function getRun(id: number): Promise<IQTestRun> {
  const { data } = await apiClient.get<IQTestRun>(`/admin/iq-test/runs/${id}`)
  return data
}

export async function triggerNow(): Promise<IQTestRun> {
  const { data } = await apiClient.post<IQTestRun>('/admin/iq-test/run')
  return data
}

export async function deleteRun(id: number): Promise<void> {
  await apiClient.delete(`/admin/iq-test/runs/${id}`)
}

export const iqTestAPI = {
  getState,
  updateConfig,
  listRuns,
  getRun,
  triggerNow,
  deleteRun
}

export default iqTestAPI
