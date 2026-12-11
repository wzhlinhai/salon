// 别名（#618）：编辑表单里别名是单独一个操作，有变化才发。后端会去空白、去重，所以这里也按整理后的比。
export function sameList(saved: readonly string[], edited: readonly string[]): boolean {
  const tidy = (list: readonly string[]) => list.map(a => a.trim()).filter(Boolean)
  const a = tidy(saved)
  const b = tidy(edited)
  return a.length === b.length && a.every((value, index) => value === b[index])
}
