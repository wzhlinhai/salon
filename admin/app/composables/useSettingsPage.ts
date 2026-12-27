import type { InjectionKey, Ref } from 'vue'
import type { components } from '~/utils/api'

// 设置页各块共用的一份规则：页面读一次，下面每一块从这里拿，改完一起刷新。
export type Setting = components['schemas']['Setting']

export interface SettingsPage {
  settings: Readonly<Ref<Setting[]>>
  today: Readonly<Ref<string>>
  editable: Readonly<Ref<boolean>>
  // 全局搜索跳过来的那一项：亮一下。
  flash: Readonly<Ref<string>>
  reload: () => Promise<void>
}

const KEY: InjectionKey<SettingsPage> = Symbol('settings-page')

export const provideSettingsPage = (page: SettingsPage) => provide(KEY, page)
export const useSettingsPage = () => inject(KEY)!
