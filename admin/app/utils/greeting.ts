import { storeClock } from '~/utils/storeClock'

// 登录页和「问 AI」没说话时的问候：按钟点分几段，每段几句，按日期轮着来，同一天里刷新不变。每句连标点最多 8 个字，一行放得下。
// 用到的字单独切了一份字体（public/fonts/greeting.woff2），改句子要按 main.css 里 Greeting 那段的说明重新切。
export const GREETINGS: [until: number, lines: string[]][] = [
  [5, ['夜深了，早点歇', '夜猫子，还没睡？']],
  [9, ['早上好，起得真早', '早，新的一天']],
  [11, ['早上好，开工啦', '早，先喝口水']],
  [13, ['中午好，吃了吗？', '中午好，歇一会儿']],
  [18, ['下午好，来杯水？', '下午好，接着忙']],
  [22, ['晚上好，辛苦了', '晚上好，还在忙？']],
  [24, ['晚上好，夜猫子', '夜深了，收工吧']]
]

export function greetingAt(at: Date) {
  const { minutes, date } = storeClock(at)
  const lines = (GREETINGS.find(([until]) => minutes < until * 60) ?? GREETINGS.at(-1)!)[1]
  return lines[date % lines.length]!
}
