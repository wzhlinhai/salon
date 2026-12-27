// 员工名册和员工详情共用的月份：写在网址 ?month=，默认本月，不写；从名册点进一个人还是同一个月。
export function useMonthQuery(today: Ref<string>) {
  const route = useRoute()
  const router = useRouter()
  const current = computed(() => today.value.slice(0, 7))
  const month = computed({
    get: () => {
      const asked = String(route.query.month ?? '')
      return /^\d{4}-(0[1-9]|1[0-2])$/.test(asked) && asked <= current.value ? asked : current.value
    },
    set: (value: string) => {
      void router.replace({ query: { ...route.query, month: value === current.value ? undefined : value } })
    }
  })
  return { month, current }
}
