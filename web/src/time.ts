// Time formatting: HH:MM in tables, the full date as tooltip, and compact
// spans ("42m", "2h 5m") for durations and ages.
import { useEffect, useState } from 'react'

function valid(t?: string): t is string {
  return !!t && !t.startsWith('0001-')
}

// hhmm is the local time of day, e.g. "08:48"; "" without a time.
export function hhmm(t?: string): string {
  if (!valid(t)) return ''
  return new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false })
}

// formatTime is the full local date and time.
export function formatTime(t?: string): string {
  return valid(t) ? new Date(t).toLocaleString() : ''
}

// span is a compact duration in minutes and up: "<1m", "42m", "2h 5m", "3d 4h".
export function span(ms: number): string {
  const m = Math.floor(ms / 60000)
  if (m < 1) return '<1m'
  if (m < 60) return `${m}m`
  const h = Math.floor(m / 60)
  if (h < 24) return m % 60 ? `${h}h ${m % 60}m` : `${h}h`
  const d = Math.floor(h / 24)
  return h % 24 ? `${d}d ${h % 24}h` : `${d}d`
}

// took is the duration of a finished node run or job, down to milliseconds.
export function took(start: string, end?: string): string {
  if (!valid(end)) return ''
  const ms = new Date(end).getTime() - new Date(start).getTime()
  if (!(ms >= 0)) return ''
  if (ms < 1000) return `${ms}ms`
  const s = Math.round(ms / 1000)
  return s < 60 ? `${s}s` : span(ms)
}

export function age(t: string | undefined, now: number): string {
  return valid(t) ? span(now - new Date(t).getTime()) : ''
}

// The one interval shared by all active subscribers: it exists only while
// at least one is subscribed.
const subs = new Set<(n: number) => void>()
let timer: ReturnType<typeof setInterval> | undefined

// subscribe adds a listener called every second with the current time and
// starts the interval when it is the first one.
export function subscribe(f: (n: number) => void): void {
  subs.add(f)
  if (timer === undefined) timer = setInterval(() => subs.forEach((g) => g(Date.now())), 1000)
}

// unsubscribe removes a listener and clears the interval with the last one.
export function unsubscribe(f: (n: number) => void): void {
  subs.delete(f)
  if (!subs.size && timer !== undefined) {
    clearInterval(timer)
    timer = undefined
  }
}

// ticking tells whether the shared interval exists.
export function ticking(): boolean {
  return timer !== undefined
}

// useNow is the current time; it is refreshed every second only while active,
// otherwise it is taken once.
export function useNow(active: boolean): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!active) return
    subscribe(setNow)
    return () => unsubscribe(setNow)
  }, [active])
  return now
}

// secs formats a running span with seconds: "42s", "1m 23s", then span from an hour.
export function secs(ms: number): string {
  const s = Math.floor(ms / 1000)
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m ${s % 60}s`
  return span(ms)
}

// ageLive is age with seconds, for items that are still active.
export function ageLive(t: string | undefined, now: number): string {
  return valid(t) ? secs(now - new Date(t).getTime()) : ''
}

// duration is the time between start and end, or until now while running.
export function duration(start: string | undefined, end: string | undefined, now: number): string {
  if (!valid(start)) return ''
  const to = valid(end) ? new Date(end).getTime() : now
  const ms = to - new Date(start).getTime()
  if (!(ms >= 0)) return ''
  if (!valid(end)) return secs(ms)
  if (ms < 60000) return `${Math.round(ms / 1000)}s`
  return span(ms)
}
