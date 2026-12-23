// 拼音等输入法选字时按的键（多半是回车）归输入法，不当成提交或搜索。
// Safari 选字上屏的回车在 compositionend 之后才到，isComposing 已是 false，要再看 keyCode 229。
// 只在 keydown 上判断：松开时的 keyup 和普通按键分不出来。
export function isImeKey(event: Pick<KeyboardEvent, 'isComposing' | 'keyCode'>): boolean {
  return event.isComposing || event.keyCode === 229
}
