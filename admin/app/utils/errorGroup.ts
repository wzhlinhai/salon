import type { InjectionKey } from 'vue'

// ErrorGroup 和里面的 LoadError 之间的约定：没读到的块来登记，读到了就撤掉。
export interface LoadErrorEntry { hint: () => string, retry: () => void }
export const errorGroupKey: InjectionKey<{ add: (entry: LoadErrorEntry) => void, remove: (entry: LoadErrorEntry) => void }> = Symbol('errorGroup')
