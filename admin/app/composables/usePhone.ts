// 手机宽度（DESIGN.md「手机」）：和 Tailwind 的 max-sm 同一条线。外壳、收银、预约、主按钮都按它换布局。
export function usePhone() {
  return useMediaQuery('(width < 40rem)')
}

// 手机上点开一条之后占满整屏：页面填上返回时做什么，外壳就把顶条换成返回键、收起底栏。
export interface PhoneDetail {
  label: string
  back: () => void
}

export function usePhoneDetail() {
  return useState<PhoneDetail | null>('phone-detail', () => null)
}
