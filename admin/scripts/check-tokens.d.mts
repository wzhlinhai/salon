// check-tokens.mjs 给单元测试用的类型。
export function checkSource(path: string, text: string): { line: number, match: string, why: string }[]
