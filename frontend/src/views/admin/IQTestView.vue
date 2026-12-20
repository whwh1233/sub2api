<template>
  <AppLayout>
    <div class="iq-page space-y-6 pb-12">
      <!-- Top Control & Summary Card -->
      <section
        class="rounded-3xl border border-gray-200/80 bg-white/95 p-5 shadow-sm backdrop-blur-sm dark:border-emerald-950/60 dark:bg-gradient-to-br dark:from-[#0b171b] dark:via-[#0d1920] dark:to-[#0a1319] sm:p-6"
      >
        <div class="flex flex-wrap items-start justify-between gap-4">
          <div class="min-w-0 space-y-2">
            <div class="flex flex-wrap items-center gap-2.5">
              <span
                class="inline-flex items-center gap-1.5 rounded-full bg-emerald-50 px-2.5 py-1 text-xs font-semibold text-emerald-700 ring-1 ring-emerald-200 dark:bg-emerald-500/15 dark:text-emerald-300 dark:ring-emerald-500/30"
              >
                <span
                  class="h-1.5 w-1.5 rounded-full"
                  :class="state?.config.enabled ? 'animate-pulse bg-emerald-500' : 'bg-gray-400'"
                ></span>
                {{ state?.resolved_group || 'ora-studio-private' }}
              </span>
              <span
                class="inline-flex items-center rounded-full bg-indigo-50 px-2.5 py-1 font-mono text-xs font-medium text-indigo-700 ring-1 ring-indigo-200 dark:bg-indigo-500/15 dark:text-indigo-300 dark:ring-indigo-500/30"
              >
                {{ state?.config.model || 'gpt-6.3-astra' }}
              </span>
              <span
                v-if="state"
                class="inline-flex items-center rounded-full bg-gray-100 px-2.5 py-1 text-xs text-gray-600 dark:bg-white/5 dark:text-gray-300"
              >
                可用账号 {{ state.account_count }} 个
              </span>
            </div>

            <h1 class="text-2xl font-black tracking-tight text-gray-900 dark:text-white">
              智商测试
            </h1>

            <p class="max-w-3xl text-sm leading-relaxed text-gray-600 dark:text-gray-300/85">
              每 <strong class="font-semibold text-gray-900 dark:text-white">{{ intervalMinutes }} 分钟</strong>
              自动向 <code class="rounded bg-gray-100 px-1.5 py-0.5 font-mono text-xs dark:bg-white/10">ora-studio-private</code>
              分组的 <code class="rounded bg-gray-100 px-1.5 py-0.5 font-mono text-xs dark:bg-white/10">gpt-6.3-astra</code>
              发送原始指令（不附带任何内置 skill / 系统提示词），直接渲染返回的 HTML/SVG 2D 动画以观察模型表现。
            </p>

            <div
              class="inline-flex max-w-full items-center gap-2 rounded-xl border border-gray-200/80 bg-gray-50 px-3 py-1.5 text-xs text-gray-600 dark:border-white/10 dark:bg-white/[0.04] dark:text-gray-300"
            >
              <span class="shrink-0 font-semibold text-emerald-600 dark:text-emerald-400">指令</span>
              <span class="truncate font-mono">{{ state?.config.prompt || defaultPrompt }}</span>
            </div>
          </div>

          <!-- Controls: Switch + Run Now + Refresh -->
          <div class="flex flex-wrap items-center gap-3">
            <!-- Master On/Off Toggle -->
            <button
              type="button"
              role="switch"
              :aria-checked="Boolean(state?.config.enabled)"
              :disabled="toggling || !state"
              class="group flex items-center gap-3 rounded-2xl border px-4 py-2.5 text-left transition-all"
              :class="
                state?.config.enabled
                  ? 'border-emerald-300 bg-emerald-50/90 text-emerald-900 hover:bg-emerald-100/80 dark:border-emerald-500/40 dark:bg-emerald-500/15 dark:text-emerald-100 dark:hover:bg-emerald-500/20'
                  : 'border-gray-200 bg-gray-50 text-gray-700 hover:bg-gray-100 dark:border-white/10 dark:bg-white/[0.04] dark:text-gray-200 dark:hover:bg-white/[0.08]'
              "
              @click="handleToggleEnabled"
            >
              <span
                class="relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors"
                :class="state?.config.enabled ? 'bg-emerald-500' : 'bg-gray-300 dark:bg-gray-600'"
              >
                <span
                  class="inline-block h-4 w-4 transform rounded-full bg-white shadow transition-transform"
                  :class="state?.config.enabled ? 'translate-x-6' : 'translate-x-1'"
                />
              </span>
              <div class="leading-tight">
                <div class="text-xs font-bold">
                  {{ state?.config.enabled ? '自动测试已开启' : '自动测试已关闭' }}
                </div>
                <div class="text-[11px] opacity-75">
                  {{ state?.config.enabled ? `每 ${intervalMinutes} 分钟自动运行` : '点击随时开启' }}
                </div>
              </div>
            </button>

            <!-- Run Now -->
            <button
              type="button"
              :disabled="triggering || state?.running"
              class="inline-flex items-center gap-2 rounded-2xl bg-emerald-600 px-4 py-3 text-sm font-semibold text-white shadow-sm transition-all hover:bg-emerald-500 disabled:cursor-not-allowed disabled:opacity-60"
              @click="handleTriggerNow"
            >
              <span
                v-if="triggering || state?.running"
                class="h-4 w-4 animate-spin rounded-full border-2 border-white/30 border-t-white"
              ></span>
              <svg v-else class="h-4 w-4" fill="currentColor" viewBox="0 0 20 20">
                <path
                  d="M6.3 2.841A1.5 1.5 0 004 4.11V15.89a1.5 1.5 0 002.3 1.269l9.344-5.89a1.5 1.5 0 000-2.538L6.3 2.84z"
                />
              </svg>
              <span>{{ state?.running ? '正在生成...' : '立即跑一次' }}</span>
            </button>

            <!-- Refresh -->
            <button
              type="button"
              :disabled="loading"
              class="inline-flex h-11 w-11 items-center justify-center rounded-2xl border border-gray-200 bg-white text-gray-600 transition-colors hover:bg-gray-50 dark:border-white/10 dark:bg-white/[0.04] dark:text-gray-300 dark:hover:bg-white/[0.08]"
              title="刷新"
              @click="loadAll(false)"
            >
              <svg
                class="h-4 w-4"
                :class="loading ? 'animate-spin' : ''"
                fill="none"
                stroke="currentColor"
                stroke-width="2"
                viewBox="0 0 24 24"
              >
                <path
                  stroke-linecap="round"
                  stroke-linejoin="round"
                  d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15"
                />
              </svg>
            </button>
          </div>
        </div>

        <!-- Stats & Filter Bar -->
        <div
          class="mt-5 flex flex-wrap items-center justify-between gap-3 border-t border-gray-100 pt-4 dark:border-white/10"
        >
          <div class="flex flex-wrap items-center gap-3 text-sm text-gray-600 dark:text-gray-300">
            <span>
              最近 24 小时已测
              <strong class="font-bold tabular-nums text-gray-900 dark:text-white">{{ state?.total_24h ?? 0 }}</strong>
              次
            </span>
            <span class="text-gray-300 dark:text-gray-600">·</span>
            <span>
              成功
              <strong class="font-bold tabular-nums text-emerald-600 dark:text-emerald-400">
                {{ state?.success_24h ?? 0 }} / {{ state?.total_24h ?? 0 }}
              </strong>
              <span v-if="state && state.total_24h > 0" class="ml-1 text-xs opacity-75">
                ({{ Math.round((state.success_24h / state.total_24h) * 100) }}%)
              </span>
            </span>
            <span v-if="state && state.failed_24h > 0" class="rounded-full bg-red-500/15 px-2.5 py-0.5 text-xs font-medium text-red-600 dark:text-red-300">
              失败 {{ state.failed_24h }} 次
            </span>
            <span v-if="state?.config.enabled && state?.next_run_at" class="text-xs text-gray-500 dark:text-gray-400">
              · 下次自动运行：{{ formatTimeHHMMSS(state.next_run_at) }}
            </span>
          </div>

          <div class="flex items-center gap-1.5 rounded-full bg-gray-100 p-1 dark:bg-white/[0.06]">
            <button
              v-for="opt in rangeOptions"
              :key="opt.hours"
              type="button"
              class="rounded-full px-3 py-1 text-xs font-medium transition-all"
              :class="
                selectedHours === opt.hours
                  ? 'bg-white text-gray-900 shadow-sm dark:bg-emerald-500 dark:text-slate-950'
                  : 'text-gray-600 hover:text-gray-900 dark:text-gray-300 dark:hover:text-white'
              "
              @click="changeHours(opt.hours)"
            >
              {{ opt.label }}
            </button>
          </div>
        </div>
      </section>

      <!-- Error Notice -->
      <div
        v-if="errorMsg"
        class="rounded-2xl border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-950/40 dark:text-red-300"
      >
        {{ errorMsg }}
      </div>

      <!-- Empty State -->
      <div
        v-if="!loading && groupedByHour.length === 0"
        class="flex flex-col items-center justify-center rounded-3xl border border-dashed border-gray-300 bg-white/60 px-6 py-16 text-center dark:border-white/10 dark:bg-[#0c161c]/70"
      >
        <div
          class="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl bg-emerald-50 text-emerald-600 dark:bg-emerald-500/15 dark:text-emerald-400"
        >
          <svg class="h-7 w-7" fill="none" stroke="currentColor" stroke-width="1.8" viewBox="0 0 24 24">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              d="M9.75 3.104v5.714a2.25 2.25 0 01-.659 1.591L5 14.5M9.75 3.104c-.251.023-.501.05-.75.082m.75-.082a24.301 24.301 0 014.5 0m0 0v5.714c0 .597.237 1.17.659 1.591L19.8 15.3M14.25 3.104c.251.023.501.05.75.082M19.8 15.3l-1.57.393A9.065 9.065 0 0112 15a9.065 9.065 0 00-6.23-.693L5 14.5m14.8.8l1.402 1.402c1.232 1.232.65 3.318-1.067 3.611A48.309 48.309 0 0112 21c-2.773 0-5.491-.235-8.135-.687-1.718-.293-2.3-2.379-1.067-3.61L5 14.5"
            />
          </svg>
        </div>
        <h3 class="text-base font-bold text-gray-900 dark:text-white">还没有测试记录</h3>
        <p class="mt-1 max-w-md text-sm text-gray-500 dark:text-gray-400">
          点击右上角「立即跑一次」测试 gpt-6.3-astra，或打开「自动测试」开关，每 {{ intervalMinutes }} 分钟自动生成一次鹈鹕骑自行车 2D SVG 动画。
        </p>
      </div>

      <!-- Hourly Timeline Gallery (modeled after screenshot) -->
      <div v-else class="space-y-8">
        <section
          v-for="bucket in groupedByHour"
          :key="bucket.key"
          class="flex flex-col gap-4 lg:flex-row lg:items-start lg:gap-6"
        >
          <!-- Left Hour Rail -->
          <div class="flex shrink-0 items-baseline gap-3 lg:w-28 lg:flex-col lg:gap-1 lg:pt-1">
            <div class="text-2xl font-black tracking-tight text-gray-900 dark:text-white">
              {{ bucket.hourLabel }}
            </div>
            <div class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ bucket.dateLabel }}
            </div>
            <div
              class="text-xs font-semibold"
              :class="
                bucket.failedCount === 0
                  ? 'text-emerald-600 dark:text-emerald-400'
                  : 'text-amber-600 dark:text-amber-400'
              "
            >
              <template v-if="bucket.runningCount > 0">
                运行中 {{ bucket.runningCount }}
              </template>
              <template v-else-if="bucket.failedCount === 0">
                全部成功
              </template>
              <template v-else>
                成功 {{ bucket.successCount }}/{{ bucket.runs.length }}
              </template>
            </div>
          </div>

          <!-- Cards Grid -->
          <div
            class="grid flex-1 grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 2xl:grid-cols-5"
          >
            <article
              v-for="run in bucket.runs"
              :key="run.id"
              class="group flex cursor-pointer flex-col overflow-hidden rounded-2xl border border-gray-200/90 bg-white shadow-sm transition-all hover:-translate-y-0.5 hover:border-emerald-400/70 hover:shadow-md dark:border-white/10 dark:bg-[#0e1a20] dark:hover:border-emerald-500/40"
              @click="openDetail(run)"
            >
              <!-- 16:10 Preview Canvas -->
              <div class="relative aspect-[16/10] w-full overflow-hidden bg-slate-900">
                <!-- Running -->
                <div
                  v-if="run.status === 'running'"
                  class="flex h-full w-full flex-col items-center justify-center gap-2.5 bg-gradient-to-br from-slate-900 via-emerald-950/50 to-slate-900 p-4 text-center"
                >
                  <span
                    class="h-7 w-7 animate-spin rounded-full border-2 border-emerald-400/30 border-t-emerald-400"
                  ></span>
                  <span class="text-xs font-medium text-emerald-300">正在生成 2D SVG 动画...</span>
                </div>

                <!-- Failed -->
                <div
                  v-else-if="run.status === 'failed'"
                  class="flex h-full w-full flex-col items-center justify-center gap-2 bg-gradient-to-br from-red-950/80 via-slate-900 to-slate-950 p-4 text-center"
                >
                  <span class="rounded-full bg-red-500/20 px-2.5 py-0.5 text-xs font-semibold text-red-300">
                    请求失败
                  </span>
                  <p class="line-clamp-3 text-xs text-red-200/80">
                    {{ run.error_message || '未知错误' }}
                  </p>
                </div>

                <!-- Success with HTML/SVG -->
                <template v-else-if="run.extracted_html">
                  <div
                    :ref="(el) => bindThumbContainer(run.id, el as HTMLElement | null)"
                    class="relative h-full w-full overflow-hidden bg-slate-900"
                  >
                    <iframe
                      class="pointer-events-none absolute left-0 top-0 origin-top-left border-0 bg-white"
                      :style="thumbIframeStyle(run.id)"
                      sandbox="allow-scripts"
                      loading="lazy"
                      :srcdoc="run.extracted_html"
                      :title="`IQ Test #${run.id}`"
                    />
                  </div>
                  <span
                    v-if="run.has_animation"
                    class="absolute right-2.5 top-2.5 inline-flex items-center gap-1 rounded-md bg-white/90 px-2 py-0.5 text-[11px] font-bold text-indigo-700 shadow-sm backdrop-blur-sm"
                  >
                    <span>▶</span>
                    <span>动画</span>
                  </span>
                  <span
                    v-else-if="run.has_svg"
                    class="absolute right-2.5 top-2.5 inline-flex items-center rounded-md bg-white/90 px-2 py-0.5 text-[11px] font-bold text-emerald-700 shadow-sm"
                  >
                    SVG
                  </span>
                </template>

                <!-- Success but no SVG extracted -->
                <div
                  v-else
                  class="flex h-full w-full flex-col items-center justify-center gap-1.5 bg-slate-900 p-4 text-center"
                >
                  <span class="rounded-full bg-amber-500/20 px-2.5 py-0.5 text-xs font-semibold text-amber-300">
                    未提取到 SVG
                  </span>
                  <span class="text-[11px] text-slate-400">点击查看原始回复</span>
                </div>
              </div>

              <!-- Card Footer Metadata -->
              <div class="flex flex-1 flex-col justify-between gap-2 p-3.5">
                <div>
                  <div class="flex items-center justify-between gap-2">
                    <h3 class="truncate text-sm font-bold text-gray-900 dark:text-white">
                      鹈鹕骑自行车 · {{ run.has_animation ? '动画' : run.has_svg ? 'SVG' : '文本' }}
                    </h3>
                    <span
                      class="shrink-0 rounded px-1.5 py-0.5 text-[10px] font-medium"
                      :class="
                        run.trigger_source === 'manual'
                          ? 'bg-sky-50 text-sky-700 dark:bg-sky-500/15 dark:text-sky-300'
                          : 'bg-gray-100 text-gray-600 dark:bg-white/10 dark:text-gray-300'
                      "
                    >
                      {{ run.trigger_source === 'manual' ? '手动' : '定时' }}
                    </span>
                  </div>

                  <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-xs text-gray-500 dark:text-gray-400">
                    <span>{{ run.model }}</span>
                    <span
                      v-if="run.response_model && run.response_model !== run.model"
                      class="text-amber-600 dark:text-amber-400"
                      :title="`上游返回模型: ${run.response_model}`"
                    >
                      → {{ run.response_model }}
                    </span>
                  </div>

                  <div v-if="run.account_name" class="mt-0.5 truncate text-[11px] text-gray-400 dark:text-gray-500">
                    {{ run.account_name }}
                  </div>
                </div>

                <div class="flex items-center justify-between pt-1 text-xs">
                  <span class="tabular-nums text-gray-500 dark:text-gray-400">
                    {{ formatTimeHHMM(run.created_at) }}
                    <template v-if="run.duration_ms > 0">
                      · {{ formatDuration(run.duration_ms) }}
                    </template>
                  </span>

                  <span
                    class="rounded-md px-2 py-0.5 text-[11px] font-semibold"
                    :class="statusBadgeClass(run)"
                  >
                    {{ statusBadgeText(run) }}
                  </span>
                </div>
              </div>
            </article>
          </div>
        </section>
      </div>
    </div>

    <!-- Fullscreen / Detail Modal -->
    <Teleport to="body">
      <div
        v-if="activeRun"
        class="fixed inset-0 z-50 flex items-center justify-center bg-black/75 p-4 backdrop-blur-sm"
        @click.self="closeDetail"
      >
        <div
          class="flex max-h-[94vh] w-full max-w-6xl flex-col overflow-hidden rounded-3xl border border-gray-200 bg-white shadow-2xl dark:border-white/10 dark:bg-[#0d181e]"
        >
          <!-- Modal Header -->
          <div
            class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-200 px-5 py-4 dark:border-white/10"
          >
            <div class="min-w-0">
              <div class="flex flex-wrap items-center gap-2">
                <h2 class="text-lg font-bold text-gray-900 dark:text-white">
                  鹈鹕骑自行车 · #{{ activeRun.id }}
                </h2>
                <span class="rounded-md px-2 py-0.5 text-xs font-semibold" :class="statusBadgeClass(activeRun)">
                  {{ statusBadgeText(activeRun) }}
                </span>
                <span class="font-mono text-xs text-gray-500 dark:text-gray-400">
                  {{ activeRun.model }}
                  <template v-if="activeRun.response_model && activeRun.response_model !== activeRun.model">
                    → {{ activeRun.response_model }}
                  </template>
                </span>
              </div>
              <div class="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-gray-500 dark:text-gray-400">
                <span>{{ formatFullTime(activeRun.created_at) }}</span>
                <span v-if="activeRun.duration_ms > 0">耗时 {{ formatDuration(activeRun.duration_ms) }}</span>
                <span v-if="activeRun.account_name">账号：{{ activeRun.account_name }}</span>
                <span>分组：{{ activeRun.group_name }}</span>
              </div>
            </div>

            <div class="flex items-center gap-2">
              <button
                v-if="activeRun.extracted_html"
                type="button"
                class="rounded-xl border border-gray-200 px-3 py-1.5 text-xs font-medium text-gray-700 hover:bg-gray-50 dark:border-white/10 dark:text-gray-200 dark:hover:bg-white/10"
                @click="openInNewTab(activeRun.extracted_html)"
              >
                新窗口打开
              </button>
              <button
                v-if="activeRun.extracted_html || activeRun.raw_output"
                type="button"
                class="rounded-xl border border-gray-200 px-3 py-1.5 text-xs font-medium text-gray-700 hover:bg-gray-50 dark:border-white/10 dark:text-gray-200 dark:hover:bg-white/10"
                @click="copyCode"
              >
                {{ copied ? '已复制' : '复制源码' }}
              </button>
              <button
                type="button"
                class="rounded-xl border border-red-200 px-3 py-1.5 text-xs font-medium text-red-600 hover:bg-red-50 dark:border-red-500/30 dark:text-red-300 dark:hover:bg-red-500/15"
                @click="handleDeleteRun(activeRun.id)"
              >
                删除
              </button>
              <button
                type="button"
                class="inline-flex h-8 w-8 items-center justify-center rounded-xl text-gray-400 hover:bg-gray-100 hover:text-gray-700 dark:hover:bg-white/10 dark:hover:text-white"
                @click="closeDetail"
              >
                ✕
              </button>
            </div>
          </div>

          <!-- Modal Tabs -->
          <div class="flex items-center gap-1 border-b border-gray-200 px-5 py-2 dark:border-white/10">
            <button
              type="button"
              class="rounded-lg px-3 py-1.5 text-xs font-semibold transition-colors"
              :class="
                modalTab === 'preview'
                  ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                  : 'text-gray-500 hover:text-gray-800 dark:text-gray-400 dark:hover:text-white'
              "
              @click="modalTab = 'preview'"
            >
              动画预览
            </button>
            <button
              type="button"
              class="rounded-lg px-3 py-1.5 text-xs font-semibold transition-colors"
              :class="
                modalTab === 'html'
                  ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                  : 'text-gray-500 hover:text-gray-800 dark:text-gray-400 dark:hover:text-white'
              "
              @click="modalTab = 'html'"
            >
              HTML / SVG 源码
            </button>
            <button
              type="button"
              class="rounded-lg px-3 py-1.5 text-xs font-semibold transition-colors"
              :class="
                modalTab === 'raw'
                  ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                  : 'text-gray-500 hover:text-gray-800 dark:text-gray-400 dark:hover:text-white'
              "
              @click="modalTab = 'raw'"
            >
              原始回复
            </button>
          </div>

          <!-- Modal Body -->
          <div class="min-h-0 flex-1 overflow-auto p-5">
            <div v-if="detailLoading" class="flex h-96 items-center justify-center">
              <span class="h-8 w-8 animate-spin rounded-full border-2 border-emerald-500/30 border-t-emerald-500"></span>
            </div>

            <template v-else-if="modalTab === 'preview'">
              <div
                v-if="activeRun.extracted_html"
                class="h-[76vh] w-full overflow-hidden rounded-2xl border border-gray-200 bg-white dark:border-white/10"
              >
                <iframe
                  class="h-full w-full border-0"
                  sandbox="allow-scripts"
                  :srcdoc="activeRun.extracted_html"
                  :title="`IQ Test Preview #${activeRun.id}`"
                />
              </div>
              <div
                v-else
                class="flex h-72 flex-col items-center justify-center rounded-2xl border border-dashed border-gray-300 p-6 text-center dark:border-white/10"
              >
                <p class="text-sm font-medium text-gray-600 dark:text-gray-300">
                  {{ activeRun.error_message || '本次回复未包含可渲染的 HTML / SVG 内容' }}
                </p>
              </div>
            </template>

            <pre
              v-else-if="modalTab === 'html'"
              class="max-h-[62vh] overflow-auto rounded-2xl bg-slate-950 p-4 font-mono text-xs leading-relaxed text-emerald-200"
            >{{ activeRun.extracted_html || activeRun.extracted_svg || '(无 HTML/SVG 内容)' }}</pre>

            <pre
              v-else
              class="max-h-[62vh] overflow-auto whitespace-pre-wrap break-words rounded-2xl bg-slate-950 p-4 font-mono text-xs leading-relaxed text-slate-200"
            >{{ activeRun.raw_output || activeRun.error_message || '(无原始输出)' }}</pre>
          </div>
        </div>
      </div>
    </Teleport>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import { iqTestAPI, type IQTestRun, type IQTestStatusSummary } from '@/api/admin/iqTest'

const defaultPrompt = '创建一个 html 内容是 svg 绘制一个鹈鹕骑自行车的 2D 动画'

const state = ref<IQTestStatusSummary | null>(null)
const intervalMinutes = computed(() => Math.max(1, Math.round((state.value?.config.interval_seconds || 1800) / 60)))
const runs = ref<IQTestRun[]>([])
const loading = ref(false)
const toggling = ref(false)
const triggering = ref(false)
const errorMsg = ref('')
const selectedHours = ref(24)

const activeRun = ref<IQTestRun | null>(null)
const detailLoading = ref(false)
const modalTab = ref<'preview' | 'html' | 'raw'>('preview')
const copied = ref(false)

let pollTimer: ReturnType<typeof setInterval> | null = null

const rangeOptions = [
  { label: '最近 24 小时', hours: 24 },
  { label: '最近 7 天', hours: 168 },
  { label: '全部', hours: 0 }
]

interface HourBucket {
  key: string
  hourLabel: string
  dateLabel: string
  runs: IQTestRun[]
  successCount: number
  failedCount: number
  runningCount: number
}

const groupedByHour = computed<HourBucket[]>(() => {
  const map = new Map<string, HourBucket>()
  for (const run of runs.value) {
    const dt = new Date(run.created_at)
    const key = `${dt.getFullYear()}-${dt.getMonth() + 1}-${dt.getDate()}-${dt.getHours()}`
    let bucket = map.get(key)
    if (!bucket) {
      bucket = {
        key,
        hourLabel: `${dt.getHours()} 点`,
        dateLabel: `${dt.getMonth() + 1}月${dt.getDate()}日`,
        runs: [],
        successCount: 0,
        failedCount: 0,
        runningCount: 0
      }
      map.set(key, bucket)
    }
    bucket.runs.push(run)
    if (run.status === 'success') bucket.successCount++
    else if (run.status === 'failed') bucket.failedCount++
    else bucket.runningCount++
  }
  return Array.from(map.values())
})

const VIRTUAL_WIDTH = 1200
const VIRTUAL_HEIGHT = 750
const thumbWidths = ref<Record<number, number>>({})
const thumbObservers = new Map<number, ResizeObserver>()

function bindThumbContainer(id: number, el: HTMLElement | null) {
  const existing = thumbObservers.get(id)
  if (existing) {
    existing.disconnect()
    thumbObservers.delete(id)
  }
  if (!el) return
  const update = () => {
    const w = el.clientWidth
    if (w > 0 && thumbWidths.value[id] !== w) {
      thumbWidths.value = { ...thumbWidths.value, [id]: w }
    }
  }
  update()
  const ro = new ResizeObserver(update)
  ro.observe(el)
  thumbObservers.set(id, ro)
}

function thumbIframeStyle(id: number) {
  const width = thumbWidths.value[id] || 320
  const scale = width / VIRTUAL_WIDTH
  return {
    width: `${VIRTUAL_WIDTH}px`,
    height: `${VIRTUAL_HEIGHT}px`,
    transform: `scale(${scale})`
  }
}

async function loadAll(silent = false) {
  if (!silent) loading.value = true
  errorMsg.value = ''
  try {
    const [st, list] = await Promise.all([
      iqTestAPI.getState(),
      iqTestAPI.listRuns({ limit: 120, hours: selectedHours.value })
    ])
    state.value = st
    runs.value = list
  } catch (err: any) {
    errorMsg.value = err?.response?.data?.message || err?.message || '加载智商测试数据失败'
  } finally {
    if (!silent) loading.value = false
  }
}

async function handleToggleEnabled() {
  if (!state.value || toggling.value) return
  toggling.value = true
  errorMsg.value = ''
  try {
    const nextEnabled = !state.value.config.enabled
    await iqTestAPI.updateConfig({ enabled: nextEnabled })
    await loadAll(true)
  } catch (err: any) {
    errorMsg.value = err?.response?.data?.message || err?.message || '切换开关失败'
  } finally {
    toggling.value = false
  }
}

async function handleTriggerNow() {
  if (triggering.value || state.value?.running) return
  triggering.value = true
  errorMsg.value = ''
  try {
    await iqTestAPI.triggerNow()
    await loadAll(true)
  } catch (err: any) {
    errorMsg.value = err?.response?.data?.message || err?.message || '触发测试失败'
  } finally {
    triggering.value = false
  }
}

async function changeHours(hours: number) {
  selectedHours.value = hours
  await loadAll(false)
}

async function openDetail(run: IQTestRun) {
  activeRun.value = run
  modalTab.value = run.extracted_html ? 'preview' : 'raw'
  copied.value = false
  detailLoading.value = true
  try {
    const full = await iqTestAPI.getRun(run.id)
    activeRun.value = full
  } catch {
    // Keep list snapshot if detail fetch fails
  } finally {
    detailLoading.value = false
  }
}

function closeDetail() {
  activeRun.value = null
}

async function handleDeleteRun(id: number) {
  try {
    await iqTestAPI.deleteRun(id)
    if (activeRun.value?.id === id) {
      activeRun.value = null
    }
    await loadAll(true)
  } catch (err: any) {
    errorMsg.value = err?.response?.data?.message || err?.message || '删除失败'
  }
}

async function copyCode() {
  if (!activeRun.value) return
  const text =
    modalTab.value === 'raw'
      ? activeRun.value.raw_output || ''
      : activeRun.value.extracted_html || activeRun.value.extracted_svg || activeRun.value.raw_output || ''
  try {
    await navigator.clipboard.writeText(text)
    copied.value = true
    setTimeout(() => {
      copied.value = false
    }, 1500)
  } catch {
    // ignore clipboard failure
  }
}

function openInNewTab(html: string) {
  const blob = new Blob([html], { type: 'text/html;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  window.open(url, '_blank', 'noopener,noreferrer')
  setTimeout(() => URL.revokeObjectURL(url), 60_000)
}

function formatTimeHHMM(iso: string): string {
  const d = new Date(iso)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

function formatTimeHHMMSS(iso: string): string {
  const d = new Date(iso)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}:${String(d.getSeconds()).padStart(2, '0')}`
}

function formatFullTime(iso: string): string {
  const d = new Date(iso)
  return d.toLocaleString('zh-CN', { hour12: false })
}

function formatDuration(ms: number): string {
  if (ms < 1000) return `${ms}ms`
  return `${Math.round(ms / 1000)}s`
}

function statusBadgeText(run: IQTestRun): string {
  if (run.status === 'running') return '生成中'
  if (run.status === 'failed') return '失败'
  if (run.has_svg && run.has_animation) return 'SVG 动画'
  if (run.has_svg) return '静态 SVG'
  return '仅文本'
}

function statusBadgeClass(run: IQTestRun): string {
  if (run.status === 'running') {
    return 'bg-sky-100 text-sky-700 dark:bg-sky-500/20 dark:text-sky-300'
  }
  if (run.status === 'failed') {
    return 'bg-red-100 text-red-700 dark:bg-red-500/20 dark:text-red-300'
  }
  if (run.has_svg && run.has_animation) {
    return 'bg-emerald-100 text-emerald-700 dark:bg-emerald-500/20 dark:text-emerald-300'
  }
  if (run.has_svg) {
    return 'bg-teal-100 text-teal-700 dark:bg-teal-500/20 dark:text-teal-300'
  }
  return 'bg-amber-100 text-amber-700 dark:bg-amber-500/20 dark:text-amber-300'
}

onMounted(() => {
  loadAll(false)
  // Auto-refresh every 5s when running, otherwise every 30s.
  let tick = 0
  pollTimer = setInterval(() => {
    tick++
    const isRunning = state.value?.running || runs.value.some((r) => r.status === 'running')
    if (isRunning || tick % 6 === 0) {
      loadAll(true)
    }
  }, 5000)
})

onUnmounted(() => {
  if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
  for (const ro of thumbObservers.values()) {
    ro.disconnect()
  }
  thumbObservers.clear()
})
</script>
