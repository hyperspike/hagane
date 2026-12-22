import { watchEffect } from 'vue'

export function useTitle(title: () => string): void {
  watchEffect(() => {
    const t = title()
    document.title = t ? `${t} · Codeboard` : 'Codeboard'
  })
}
