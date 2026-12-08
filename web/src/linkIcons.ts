import { useSyncExternalStore } from 'react'
import { getJSON } from './api'
import type { PluginUI } from './pluginUI'

let current: PluginUI | undefined
let started = false
const listeners = new Set<() => void>()

function load() {
  if (started) return
  started = true
  getJSON<PluginUI>('/api/plugins/ui')
    .then((ui) => {
      current = ui
      listeners.forEach((l) => l())
    })
    .catch(() => {
      // without metadata every link shows the fallback icon
    })
}

function subscribe(l: () => void) {
  listeners.add(l)
  load()
  return () => {
    listeners.delete(l)
  }
}

// usePluginUI is the plugin UI metadata, fetched once; undefined until it arrives or when it fails.
export function usePluginUI(): PluginUI | undefined {
  return useSyncExternalStore(subscribe, () => current)
}
