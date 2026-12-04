import type { MouseEvent, ReactNode } from 'react'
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

const SYSTEM_ICONS: Record<string, ReactNode> = {
  github: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="currentColor" aria-hidden="true">
      <path d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38v-1.33c-2.23.48-2.7-1.07-2.7-1.07-.36-.92-.89-1.17-.89-1.17-.73-.5.05-.49.05-.49.8.06 1.23.83 1.23.83.71 1.22 1.87.87 2.33.66.07-.52.28-.87.5-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82a7.6 7.6 0 0 1 4 0c1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.28.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48v2.2c0 .21.15.46.55.38A8 8 0 0 0 16 8c0-4.42-3.58-8-8-8z" />
    </svg>
  ),
  jira: (
    <svg viewBox="0 0 16 16" width="14" height="14" fill="currentColor" aria-hidden="true">
      <path d="M15.4 7.4 8.6.6 8 0 2.9 5.1.6 7.4a.8.8 0 0 0 0 1.2l4.7 4.7L8 16l5.1-5.1.1-.1 2.2-2.2a.8.8 0 0 0 0-1.2zM8 10.2 5.8 8 8 5.8 10.2 8z" />
    </svg>
  ),
}

// LinkIcon shows an external link as its system's icon, the label as tooltip, and ↗ for unknown systems.
export function LinkIcon({ link, stopPropagation }: { link: { label: string; url: string; system?: string }; stopPropagation?: boolean }) {
  const icon = (link.system && SYSTEM_ICONS[link.system]) || '↗'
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

export function LinkIcons({ links, stopPropagation }: { links?: { label: string; url: string; system?: string }[]; stopPropagation?: boolean }) {
  return (
    <>
      {links?.map((l) => (
        <LinkIcon key={l.url} link={l} stopPropagation={stopPropagation} />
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
