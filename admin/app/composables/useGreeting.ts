// 按钟点换的一句问候；页面常常开着过夜，跟着钟点自己换。登录页和「问 AI」没说话时用。
export function useGreeting() {
  const greeting = ref(greetingAt(new Date()))
  const timer = setInterval(() => {
    greeting.value = greetingAt(new Date())
  }, 30_000)
  onBeforeUnmount(() => clearInterval(timer))
  return greeting
}
