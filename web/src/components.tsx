import type { MouseEvent, ReactNode } from 'react'
import { navigate } from './router'

export function Link({ to, children, className }: { to: string; children: ReactNode; className?: string }) {
  const onClick = (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    e.preventDefault()
    navigate(to)
  }
  return (
    <a href={to} onClick={onClick} className={className}>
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
