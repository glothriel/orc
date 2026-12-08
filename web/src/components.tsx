import type { MouseEvent, ReactNode } from 'react'
import type { WorkflowRunLink } from './api'
import { usePluginUI } from './linkIcons'
import { findLinkIcon } from './pluginUI'
import { navigate } from './router'
import { age, formatTime, hhmm, useNow } from './time'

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

export function LinkIcons({ links, stopPropagation }: { links?: WorkflowRunLink[]; stopPropagation?: boolean }) {
  return (
    <>
      {links?.map((l) => (
        <LinkIcon key={`${l.url}|${l.kind ?? ''}`} link={l} stopPropagation={stopPropagation} />
      ))}
    </>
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
export function Since({ at }: { at?: string }) {
  const now = useNow()
  if (!hhmm(at)) return null
  return (
    <span className="since" title={formatTime(at)}>
      {hhmm(at)} <span className="muted">({age(at, now)})</span>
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
          <span className="effect-ico">{e.kind === 'commit' ? '◉' : '⎇'}</span> {e.label}
        </span>
      ))}
    </>
  )
}
