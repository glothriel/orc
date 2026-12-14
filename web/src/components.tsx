import { type MouseEvent, type ReactNode, useEffect, useRef, useState } from 'react'
import { nextOpen } from './menu'
import type { WorkflowRunLink } from './api'
import { usePluginUI } from './linkIcons'
import { findLinkIcon } from './pluginUI'
import { navigate } from './router'
import { age, ageLive, formatTime, hhmm, useNow } from './time'

export function Link({ to, children, className, title }: { to: string; children: ReactNode; className?: string; title?: string }) {
  const onClick = (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    e.preventDefault()
    navigate(to)
  }
  return (
    <a href={to} onClick={onClick} className={className} title={title}>
      {children}
    </a>
  )
}

export function Status({ status }: { status: string }) {
  return <span className={'status status-' + (status || 'none')}>{status || '—'}</span>
}

export function JSONView({ value }: { value: unknown }) {
  if (value === undefined || value === null) return <p className="muted">none</p>
  return <pre className="json">{JSON.stringify(value, null, 2)}</pre>
}

// LinkIcon shows an external link as the icon of its system and kind, the label as tooltip, and ↗ without metadata for the pair.
export function LinkIcon({ link, stopPropagation }: { link: WorkflowRunLink; stopPropagation?: boolean }) {
  const entry = findLinkIcon(usePluginUI(), link.system, link.kind)
  const icon = entry ? (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="currentColor" aria-hidden="true">
      {entry.icon.map((d) => (
        <path key={d} d={d} />
      ))}
    </svg>
  ) : (
    '↗'
  )
  return (
    <a
      className="ext link-icon"
      href={link.url}
      title={link.label || link.url}
      aria-label={link.label || link.url}
      target="_blank"
      rel="noreferrer"
      onClick={stopPropagation ? (e) => e.stopPropagation() : undefined}
    >
      {icon}
    </a>
  )
}

// Time is the time of day, with the full date as tooltip.
export function Time({ at }: { at?: string }) {
  return (
    <span className="since" title={formatTime(at)}>
      {hhmm(at)}
    </span>
  )
}

// Since is "HH:MM (42m)": the time of day and how long ago.
// With live it ticks every second and shows seconds.
export function Since({ at, live }: { at?: string; live?: boolean }) {
  const now = useNow(!!live)
  if (!hhmm(at)) return null
  return (
    <span className="since" title={formatTime(at)}>
      {hhmm(at)} <span className="muted">({live ? ageLive(at, now) : age(at, now)})</span>
    </span>
  )
}

// Filters lists stored subscription filters raw, joined by "or".
export function Filters({ list }: { list?: string[] }) {
  return (
    <>
      {list?.map((f, i) => (
        <span key={i}>
          {i > 0 && <span className="muted"> or </span>}
          <code>{f}</code>
        </span>
      ))}
    </>
  )
}

// EffectList shows side effects (commit pushed, branch pushed or deleted) as chips.
export function EffectList({ effects }: { effects?: { kind: string; label: string }[] }) {
  return (
    <>
      {effects?.map((e, i) => (
        <span key={i} className={'effect effect-' + e.kind} title={e.kind}>
          <span className="effect-ico">{e.kind === 'commit' ? '◉' : e.kind === 'issue' ? '✎' : '⎇'}</span> {e.label}
        </span>
      ))}
    </>
  )
}

// Menu is a button that opens a list of buttons (the items); an item's
// onClick closes it. Escape and a click outside close it too.
export function Menu({
  label,
  disabled,
  items,
}: {
  label: string
  disabled?: boolean
  items: { label: string; onClick: () => void; danger?: boolean; title?: string }[]
}) {
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLSpanElement>(null)
  useEffect(() => {
    if (!open) return
    const outside = (e: globalThis.MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen((o) => nextOpen(o, 'outside'))
    }
    document.addEventListener('mousedown', outside)
    return () => document.removeEventListener('mousedown', outside)
  }, [open])
  return (
    <span className="menu" ref={ref} onKeyDown={(e) => e.key === 'Escape' && setOpen((o) => nextOpen(o, 'escape'))}>
      <button className="menu-btn" aria-haspopup="menu" aria-expanded={open} aria-label={label} onClick={() => setOpen((o) => nextOpen(o, 'toggle'))} disabled={disabled}>
        …
      </button>
      {open && (
        <span className="menu-list" role="menu">
          {items.map((it) => (
            <button
              key={it.label}
              role="menuitem"
              className={it.danger ? 'danger' : undefined}
              title={it.title}
              onClick={() => {
                setOpen((o) => nextOpen(o, 'select'))
                it.onClick()
              }}
            >
              {it.label}
            </button>
          ))}
        </span>
      )}
    </span>
  )
}
