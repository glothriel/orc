import { useSyncExternalStore } from 'react'
import { getJSON } from './api'
import { defaultUI, normalizeUI, type UIInfo } from './uiInfo'

let current: UIInfo = defaultUI
let started = false
const listeners = new Set<() => void>()

function load() {
  if (started) return
  started = true
  getJSON<UIInfo>('/api/ui')
    .then((ui) => {
      current = normalizeUI(ui)
      listeners.forEach((l) => l())
    })
    .catch(() => {
      // the defaults stay; the next subscribe retries
      started = false
    })
}

function subscribe(l: () => void) {
  listeners.add(l)
  load()
  return () => {
    listeners.delete(l)
  }
}

// useUI is the title and icon of the UI, fetched once; the defaults until they arrive or when the request fails.
export function useUI(): UIInfo {
  return useSyncExternalStore(subscribe, () => current)
}
