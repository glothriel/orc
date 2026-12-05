import type { MouseEvent, ReactNode } from 'react'
import type { WorkflowRunLink } from './api'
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

const octicon = (...paths: string[]) => (
  <svg viewBox="0 0 16 16" width="14" height="14" fill="currentColor" aria-hidden="true">
    {paths.map((d) => (
      <path key={d} d={d} />
    ))}
  </svg>
)

// LINK_ICONS is keyed by "system/kind"; pairs not listed fall back to ↗.
const LINK_ICONS: Record<string, ReactNode> = {
  'github/issue': octicon(
    'M8 9.5a1.5 1.5 0 1 0 0-3 1.5 1.5 0 0 0 0 3Z',
    'M8 0a8 8 0 1 1 0 16A8 8 0 0 1 8 0ZM1.5 8a6.5 6.5 0 1 0 13 0 6.5 6.5 0 0 0-13 0Z',
  ),
  'github/pull_request': octicon(
    'M1.5 3.25a2.25 2.25 0 1 1 3 2.122v5.256a2.251 2.251 0 1 1-1.5 0V5.372A2.25 2.25 0 0 1 1.5 3.25Zm5.677-.177L9.573.677A.25.25 0 0 1 10 .854V2.5h1A2.5 2.5 0 0 1 13.5 5v5.628a2.251 2.251 0 1 1-1.5 0V5a1 1 0 0 0-1-1h-1v1.646a.25.25 0 0 1-.427.177L7.177 3.427a.25.25 0 0 1 0-.354ZM3.75 2.5a.75.75 0 1 0 0 1.5.75.75 0 0 0 0-1.5Zm0 9.5a.75.75 0 1 0 0 1.5.75.75 0 0 0 0-1.5Zm8.25.75a.75.75 0 1 0 1.5 0 .75.75 0 0 0-1.5 0Z',
  ),
  'github/comment': octicon(
    'M1 2.75C1 1.784 1.784 1 2.75 1h10.5c.966 0 1.75.784 1.75 1.75v7.5A1.75 1.75 0 0 1 13.25 12H9.06l-2.573 2.573A1.458 1.458 0 0 1 4 13.543V12H2.75A1.75 1.75 0 0 1 1 10.25Zm1.75-.25a.25.25 0 0 0-.25.25v7.5c0 .138.112.25.25.25h2a.75.75 0 0 1 .75.75v2.19l2.72-2.72a.749.749 0 0 1 .53-.22h4.5a.25.25 0 0 0 .25-.25v-7.5a.25.25 0 0 0-.25-.25Z',
  ),
  'slack/thread': octicon(
    'M1 2.75C1 1.784 1.784 1 2.75 1h10.5c.966 0 1.75.784 1.75 1.75v7.5A1.75 1.75 0 0 1 13.25 12H9.06l-2.573 2.573A1.458 1.458 0 0 1 4 13.543V12H2.75A1.75 1.75 0 0 1 1 10.25Zm1.75-.25a.25.25 0 0 0-.25.25v7.5c0 .138.112.25.25.25h2a.75.75 0 0 1 .75.75v2.19l2.72-2.72a.749.749 0 0 1 .53-.22h4.5a.25.25 0 0 0 .25-.25v-7.5a.25.25 0 0 0-.25-.25ZM5 5h6v1.5H5Zm0 2.5h4V9H5Z',
  ),
  'jira/issue': octicon(
    'M15.4 7.4 8.6.6 8 0 2.9 5.1.6 7.4a.8.8 0 0 0 0 1.2l4.7 4.7L8 16l5.1-5.1.1-.1 2.2-2.2a.8.8 0 0 0 0-1.2zM8 10.2 5.8 8 8 5.8 10.2 8z',
  ),
}

// LinkIcon shows an external link as the icon of its system and kind, the label as tooltip, and ↗ for unknown pairs.
export function LinkIcon({ link, stopPropagation }: { link: WorkflowRunLink; stopPropagation?: boolean }) {
  const icon = LINK_ICONS[`${link.system ?? ''}/${link.kind ?? ''}`] ?? '↗'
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
