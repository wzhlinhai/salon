// 页面上「正在看哪一项」（页签、筛选）写在网址里：刷新、返回、发给别人都还是这一项。
// 默认的那项不写进网址；网址里的值不在可选范围内时当作默认。keys 可以是读完数据才定的（项目类别）。
export function useQueryChoice<K extends string>(name: string, keys: MaybeRefOrGetter<readonly K[]>, fallback: K) {
  const route = useRoute()
  const router = useRouter()
  return computed<K>({
    get: () => toValue(keys).find(key => key === route.query[name]) ?? fallback,
    set: (value) => {
      void router.replace({ query: { ...route.query, [name]: value === fallback ? undefined : value } })
    }
  })
}
