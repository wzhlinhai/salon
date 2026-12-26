<script setup lang="ts">
// 行业趋势（#641）：门店 AI 每周一早上写的趋势简报，加上每个关键词在小红书、抖音的周热度和美业公众号新文章。
// 先放简报（结论），再放来源状态（哪个要重新登录），再放关键词表和每词的小走势，最后是文章。不做大屏。
import type { components } from '~/utils/api'

definePageMeta({ permission: 'report.view', title: '行业趋势', description: '每周日采集关键词热度和公众号文章，周一生成简报；仅对外发送关键词和公众号名称。', width: 'table' })

type Overview = components['schemas']['TrendOverview']
type Snapshot = components['schemas']['TrendSnapshot']
type Series = components['schemas']['TrendSeries']
type KeywordTrend = components['schemas']['KeywordTrend']
type Platform = components['schemas']['TrendSourceStatus']['platform']

const api = useApi()
const { can } = useMe()

const overview = ref<Overview>()
const snapshot = ref<Snapshot>()
const series = ref<Series>()

const { error: failed, load } = usePageLoad({
  fetch: () => [
    api.POST('/api/ops/get_trend_overview', { body: {} }),
    api.POST('/api/ops/get_trend_snapshot', { body: {} }),
    api.POST('/api/ops/get_trend_series', { body: { weeks: 8 } })
  ],
  apply: ([o, s, w]) => {
    overview.value = o.data!
    snapshot.value = s.data!
    series.value = w.data!
  },
  hasData: () => !!overview.value
})

onMounted(load)

const platformNames: Record<Platform, string> = { xiaohongshu: '小红书', douyin: '抖音', wechat: '公众号' }
const statusNames: Record<components['schemas']['TrendSourceStatus']['status'], { label: string, color: 'success' | 'warning' | 'neutral' }> = {
  ok: { label: '正常', color: 'success' },
  login_expired: { label: '需重新登录', color: 'warning' },
  disabled: { label: '没开', color: 'neutral' }
}
const signalNames: Record<KeywordTrend['signal'], string> = {
  rising: '上升', falling: '下降', flat: '持平', new: '首周，无对比', insufficient: '样本不足'
}

const expired = computed(() => overview.value?.sources.filter(s => s.status === 'login_expired') ?? [])

const md = (day: string) => day.slice(5)

function count(n: number) {
  return n >= 10_000 ? `${(n / 10_000).toFixed(1)} 万` : String(n)
}

function change(k: KeywordTrend) {
  if (k.median_change_percent == null) return '—'
  return `${k.median_change_percent > 0 ? '+' : ''}${k.median_change_percent}%`
}

// 每个关键词每个平台一条小走势：按周的互动中位数。
function weeksOf(keyword: string, platform: Platform) {
  return series.value?.keywords.find(k => k.keyword === keyword)?.platforms.find(p => p.platform === platform)?.weeks ?? []
}
</script>

<template>
  <div class="space-y-6">
    <LoadError v-if="failed" title="行业趋势加载失败" :hint="failed" @retry="load()" />
    <ListSkeleton v-else-if="!overview" :rows="4" />

    <template v-else-if="!overview.enabled">
      <EmptyState title="行业趋势未开通" hint="尚未接入小红书、抖音和公众号数据源。">
        <UButton v-if="can('settings.manage')" to="/settings/trends" color="neutral" variant="ghost" icon="i-lucide-settings" class="-ms-3" label="设置关键词和公众号" />
      </EmptyState>
    </template>

    <template v-else>
      <section data-testid="trend-brief">
        <h2 class="sec">行业简报<span v-if="overview.brief" class="ml-2 text-meta font-normal text-dimmed">{{ overview.brief.week_start }} 当周</span></h2>
        <p v-if="overview.brief" class="max-w-prose whitespace-pre-line text-pretty">{{ overview.brief.body }}</p>
        <EmptyState v-else title="暂无简报" />
      </section>

      <p v-if="overview.capped" class="text-meta text-muted" data-testid="trend-capped">
        本月搜索次数已用完（{{ overview.month_calls }} / {{ overview.monthly_limit }}），次月恢复；本周数据可能不完整。
      </p>

      <section data-testid="trend-sources">
        <h2 class="sec">来源</h2>
        <p v-if="expired.length" class="-mt-1 mb-2 text-meta text-warning">
          {{ expired.map(s => s.label).join('、') }} 登录已过期，需店长在门店电脑上重新扫码登录。
        </p>
        <div class="divide-y divide-default border-y border-default">
          <div v-for="s in overview.sources" :key="s.platform" class="flex min-h-12 items-center gap-3 px-3 py-2" :data-platform="s.platform">
            <span class="w-20 shrink-0">{{ s.label }}</span>
            <UBadge :color="statusNames[s.status].color" variant="soft" :label="statusNames[s.status].label" />
            <span class="min-w-0 flex-1 truncate text-meta text-muted">
              <template v-if="s.recent_errors">最近 {{ s.recent_errors }} 次采集失败</template>
              <template v-else-if="s.last_called_at">上次 {{ s.last_called_at.slice(0, 10) }}</template>
            </span>
          </div>
        </div>
      </section>

      <section data-testid="trend-keywords">
        <h2 class="sec">关键词<span v-if="snapshot?.week_start" class="ml-2 text-meta font-normal text-dimmed">{{ snapshot.week_start }} 当周</span></h2>
        <EmptyState v-if="!snapshot?.keywords.length" title="暂无数据" />
        <div v-else class="overflow-x-auto">
          <table class="w-full text-sm tabular-nums">
            <thead class="border-b border-default text-sm text-muted">
              <tr>
                <th scope="col" class="px-3 py-2 text-left font-normal">关键词</th>
                <th scope="col" class="px-3 text-left font-normal">平台</th>
                <th scope="col" class="px-3 text-left font-normal">走向</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">互动中位数变化</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">样本</th>
                <th scope="col" class="px-3 text-right font-normal whitespace-nowrap">爆款</th>
                <th scope="col" class="w-1/3 px-3 text-left font-normal">近 8 周</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="k in snapshot.keywords" :key="`${k.keyword}-${k.platform}`" class="border-t border-default" :data-keyword="k.keyword" :data-platform="k.platform">
                <th scope="row" class="px-3 py-2 text-left font-normal whitespace-nowrap">{{ k.keyword }}</th>
                <td class="px-3 whitespace-nowrap text-muted">{{ platformNames[k.platform as Platform] ?? k.platform }}</td>
                <td class="px-3 whitespace-nowrap" :class="k.signal === 'rising' ? 'text-highlighted font-medium' : 'text-muted'" data-col="signal">{{ signalNames[k.signal] }}</td>
                <td class="px-3 text-right" data-col="change">{{ change(k) }}</td>
                <td class="px-3 text-right" :class="!k.this_week.sample_count && 'text-dimmed'">{{ k.this_week.sample_count }}</td>
                <td class="px-3 text-right" :class="!k.this_week.hot_count && 'text-dimmed'">{{ k.this_week.hot_count }}</td>
                <td class="px-3 py-1">
                  <ReportSpark
                    v-if="weeksOf(k.keyword, k.platform as Platform).length > 1"
                    :values="weeksOf(k.keyword, k.platform as Platform).map(w => w.interaction_median)"
                    :start="md(weeksOf(k.keyword, k.platform as Platform)[0]!.week_start)"
                    :end="md(weeksOf(k.keyword, k.platform as Platform).at(-1)!.week_start)"
                    caption="互动中位数"
                  />
                  <span v-else class="text-meta text-dimmed">数据不足两周</span>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <section v-if="snapshot?.keywords.some(k => k.this_week.top.length)" data-testid="trend-top">
        <h2 class="sec">本周热门</h2>
        <ul class="divide-y divide-default border-y border-default">
          <template v-for="k in snapshot.keywords" :key="`${k.keyword}-${k.platform}`">
            <li v-for="post in k.this_week.top.slice(0, 1)" :key="post.url" class="flex min-h-12 items-center gap-3 px-3 py-2">
              <span class="w-28 shrink-0 truncate text-meta text-muted">{{ k.keyword }} · {{ platformNames[k.platform as Platform] ?? k.platform }}</span>
              <a :href="post.url" target="_blank" rel="noopener noreferrer" class="tap-area inline-flex min-w-0 flex-1 items-center hover:underline"><span class="truncate">{{ post.title }}</span></a>
              <span class="shrink-0 text-meta text-muted tabular-nums">{{ count(post.interaction) }} 互动</span>
            </li>
          </template>
        </ul>
      </section>

      <section data-testid="trend-articles">
        <h2 class="sec">公众号新文章</h2>
        <EmptyState v-if="!snapshot?.articles.length" title="本周暂无新文章" />
        <ul v-else class="divide-y divide-default border-y border-default">
          <li v-for="a in snapshot.articles" :key="a.url" class="px-3 py-2">
            <div class="flex items-center gap-3">
              <a :href="a.url" target="_blank" rel="noopener noreferrer" class="tap-area inline-flex min-w-0 flex-1 items-center hover:underline"><span class="truncate">{{ a.title }}</span></a>
              <span class="shrink-0 text-meta text-muted">{{ a.account }} · {{ md(a.published_at.slice(0, 10)) }}</span>
            </div>
            <p v-if="a.summary" class="mt-0.5 line-clamp-2 text-meta text-muted">{{ a.summary }}</p>
          </li>
        </ul>
      </section>
    </template>
  </div>
</template>
