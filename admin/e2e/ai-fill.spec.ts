import { expect, test } from '@playwright/test'
import { minutesAgo, mockAiConversation, mockAiMessage, openAiConversation } from './fixtures/aiMock'
import { expectTexts, loginOwner } from './fixtures/ui'

// AI 开单、约人、改约一次调用（工单 #615）：后端认不准（店里两位王姐、王姐有两个预约）时，回答下面出一张点选卡片，点一下就起草，不用再跟 AI 说一轮。
// e2e 环境不开 AI，卡片造不出来：对话用模拟的；解析、点选提交和起草的规则由后端测试管。

const conversationID = '00000000-0000-4000-8000-00000000c615'
const slots = { customer: { text: '王姐' }, items: [{ item: { text: '剪发', id: 'item-cut' }, staff: [{ who: { text: '阿峰', id: 'staff-feng' } }] }] }
const field = {
  path: 'customer', text: '王姐',
  candidates: [{ id: 'cust-1', label: '王姐 138****0001' }, { id: 'cust-2', label: '王姐 138****0002', hint: '别名' }]
}

function draft() {
  return {
    id: 'draft-1', operation: 'open_order', summary: '开单：王姐，剪发（阿峰）', utterance: '给王姐开个剪发，阿峰做', status: 'pending', version: 1,
    params: {}, original_params: {}, preview: { lines: [{ item_name: '剪发', price: '60.00', staff: [{ staff_name: '阿峰' }] }] },
    high_risk: false, can_confirm: true, initiator: 'staff-owner', created_at: minutesAgo(0), expires_at: minutesAgo(-60), business_date: '2026-12-11',
    decided_at: null, decided_by: '', reject_reason: null, reminder_id: null
  }
}

function orderMessages(picked: boolean) {
  return [
    mockAiMessage('user', '给王姐开个剪发，阿峰做', { id: 'm1', created_at: minutesAgo(2) }),
    mockAiMessage('assistant', '店里有两位王姐，在卡片上点一下是哪位就起草。', {
      id: 'm2',
      created_at: minutesAgo(1),
      drafts: picked ? [draft()] : [],
      choices: [{ tool_call_id: 'call_fill', op: 'fill_order', slots, fields: picked ? [] : [field], ...(picked ? { draft_id: 'draft-1' } : {}) }]
    })
  ]
}

test('最新草稿明确本人不能确认时，对话里保留待确认状态，不给确认按钮', async ({ page }) => {
  // 对话里的这份是旧快照，最新收件箱说当前员工不能确认。
  await mockAiConversation(page, { id: conversationID, title: '给王姐开剪发', messages: () => orderMessages(true) })
  await page.route('**/api/ops/list_drafts', route => route.fulfill({ json: { drafts: [{ ...draft(), can_confirm: false }] } }))
  await loginOwner(page)
  const panel = await openAiConversation(page)
  const card = panel.getByTestId('draft-card')
  await expectTexts(card, '草稿 · 待确认', '你目前不能确认这张草稿')
  await expect(card.getByTestId('draft-confirm')).toHaveCount(0)
  await expect(card.getByTestId('draft-modify')).toBeVisible()
  await expect(card.getByTestId('draft-reject')).toBeVisible()
})

test('同名顾客出点选卡片，点一下带着选中的顾客提交，卡片收起、草稿挂在回答下面；提交被拒时说原因', async ({ page }) => {
  let submitted = false
  const bodies: unknown[] = []
  await mockAiConversation(page, { id: conversationID, title: '给王姐开剪发', messages: () => orderMessages(submitted) })
  await page.route('**/api/ops/submit_fill', (route) => {
    bodies.push(route.request().postDataJSON())
    if (bodies.length === 1) return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ detail: '这张卡片已经选过、起好草稿了' }) })
    submitted = true
    return route.fulfill({ json: { status: 'drafted', draft: draft() } })
  })
  await loginOwner(page)
  const panel = await openAiConversation(page, '给王姐开剪发')

  const card = panel.getByTestId('ai-choice-card')
  await expect(card).toHaveAttribute('data-state', 'choose')
  await expect(card).toContainText('「王姐」是哪位？')
  const options = card.getByTestId('ai-choice-option')
  await expect(options).toHaveCount(2)
  await expect(options.nth(1)).toContainText('王姐 138****0002')
  await expect(options.nth(1)).toContainText('别名')

  await options.nth(1).click()
  await expect(page.getByText('这张卡片已经选过、起好草稿了', { exact: true })).toBeVisible()
  await expect(card).toHaveAttribute('data-state', 'choose')

  await options.nth(1).click()
  await expect(card).toHaveAttribute('data-state', 'drafted')
  await expect(card).toContainText('已选好，草稿在下面')
  await expect(panel.getByTestId('draft-card')).toContainText('开单：王姐，剪发（阿峰）')
  await expect(panel.getByTestId('draft-card')).toContainText('草稿 · 待确认')
  await expect(panel.getByTestId('draft-confirm')).toHaveText('确认开单')
  await expect(panel.getByTestId('ai-action')).toHaveCount(0)
  const want = { op: 'fill_order', message_id: 'm2', tool_call_id: 'call_fill', slots: { ...slots, customer: { text: '王姐', id: 'cust-2' } } }
  expect(bodies).toEqual([want, want])
})

const apptConversationID = '00000000-0000-4000-8000-0000000a0615'
const booking = { appointment: { text: '王姐的预约' }, customer: { text: '王姐', id: 'cust-1' }, starts_at: '2026-12-14T15:00:00+08:00' }
const apptField = {
  path: 'appointment', text: '王姐的预约', question: '改哪一个预约？',
  candidates: [{ id: 'appt-1', label: '12月13日 10:00 阿峰', hint: '剪发' }, { id: 'appt-2', label: '12月13日 16:00 小李' }]
}
const conflictAsk = '小李 12月14日 15:00–16:00 已有预约，换个时间还是换人？'

test('改约时顾客有几个预约，点选哪一个后带着预约编号交 booking；改到的时段被占时卡片照问换时间还是换人', async ({ page }) => {
  let submitted = false
  const bodies: unknown[] = []
  await mockAiConversation(page, {
    id: apptConversationID,
    title: '王姐改约',
    messages: () => [
      mockAiMessage('user', '王姐的预约改到后天下午三点', { id: 'a1', created_at: minutesAgo(2) }),
      mockAiMessage('assistant', '王姐有两个预约，在卡片上点一下要改哪一个。', {
        id: 'a2',
        created_at: minutesAgo(1),
        choices: [{
          tool_call_id: 'call_appt', op: 'fill_appointment', slots: {},
          booking: submitted ? { ...booking, appointment: { text: '王姐的预约', id: 'appt-2' } } : booking,
          fields: submitted ? [] : [apptField], ...(submitted ? { ask: conflictAsk } : {})
        }]
      })
    ]
  })
  await page.route('**/api/ops/submit_fill', (route) => {
    bodies.push(route.request().postDataJSON())
    submitted = true
    return route.fulfill({ json: { status: 'conflict', fields: ['starts_at', 'staff'], detail: '小李 12月14日 15:00–16:00 已有预约', ask: conflictAsk } })
  })
  await loginOwner(page)
  const panel = await openAiConversation(page, '王姐改约')

  const card = panel.getByTestId('ai-choice-card')
  await expect(card).toHaveAttribute('data-state', 'choose')
  await expect(card).toContainText('改哪一个预约？')
  const options = card.getByTestId('ai-choice-option')
  await expect(options).toHaveCount(2)
  await expect(options.first()).toContainText('12月13日 10:00 阿峰')
  await expect(options.first()).toContainText('剪发')

  await options.nth(1).click()
  await expect(card).toHaveAttribute('data-state', 'ask')
  await expect(card.getByTestId('ai-choice-ask')).toContainText(conflictAsk)
  expect(bodies).toEqual([{ op: 'fill_appointment', message_id: 'a2', tool_call_id: 'call_appt', booking: { ...booking, appointment: { text: '王姐的预约', id: 'appt-2' } } }])
})
