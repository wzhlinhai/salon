<script setup lang="ts">
// 经营页的对账表：平时收着一行灰字，展开是一张表，末行合计用接口的数。整列都没有数的列不出现（always 的除外）。
export interface ReportColumn { key: string, label: string, always?: boolean }
export interface ReportTableRow { key: string, label: string, cells: Record<string, string> }
const props = defineProps<{ title: string, first: string, columns: ReportColumn[], rows: ReportTableRow[], totals?: Record<string, string>, testid: string }>()

// 对账时翻月份、换口径，展开着的表不收回去。
const open = useState(`report-table-${props.testid}`, () => false)
const EMPTY = '—'
const cell = (cells: Record<string, string>, key: string) => cells[key] || EMPTY
const shown = computed(() => props.columns.filter(c => c.always || [...props.rows.map(r => r.cells), props.totals ?? {}].some(cells => cell(cells, c.key) !== EMPTY)))
</script>

<template>
  <div v-if="rows.length">
    <button type="button" class="unfold" :aria-expanded="open" :data-testid="`${testid}-toggle`" @click="open = !open">{{ open ? `收起${title}` : title }}</button>
    <FoldBox>
      <div v-if="open" class="mt-2">
        <slot />
        <div class="-mx-2 overflow-x-auto">
          <table class="data-table tabular-nums" :data-testid="testid">
            <thead class="bg-side">
              <tr>
                <th scope="col" class="sticky left-0 bg-side text-left">{{ first }}</th>
                <th v-for="c in shown" :key="c.key" scope="col" class="text-right whitespace-nowrap">{{ c.label }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in rows" :key="row.key" :data-row="row.key">
                <th scope="row" class="sticky left-0 bg-page text-left font-normal whitespace-nowrap">{{ row.label }}</th>
                <td v-for="c in shown" :key="c.key" class="text-right whitespace-nowrap" :class="cell(row.cells, c.key) === EMPTY && 'text-dimmed'" :data-col="c.key">{{ cell(row.cells, c.key) }}</td>
              </tr>
            </tbody>
            <tfoot v-if="totals" class="font-semibold">
              <tr class="border-t border-line" :data-testid="`${testid}-totals`">
                <th scope="row" class="sticky left-0 bg-page text-left">合计</th>
                <td v-for="c in shown" :key="c.key" class="text-right whitespace-nowrap" :data-col="c.key">{{ cell(totals, c.key) }}</td>
              </tr>
            </tfoot>
          </table>
        </div>
      </div>
    </FoldBox>
  </div>
</template>
