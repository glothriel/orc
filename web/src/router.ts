// A minimal history-API router: a handful of routes, no library.
import { useEffect, useState } from 'react'

export type WorkflowRunTab = 'timeline' | 'graph'

export type Route =
  | { page: 'workflow runs' }
  | { page: 'workflow run'; id: string; tab: WorkflowRunTab }
  | { page: 'edges' }
  | { page: 'chats' }
  | { page: 'chat'; id: string }
  | { page: 'notfound' }

export function parseRoute(pathname: string): Route {
  if (pathname === '/' || pathname === '') return { page: 'workflow runs' }
  if (pathname === '/edges') return { page: 'edges' }
  if (pathname === '/chats') return { page: 'chats' }
  const c = /^\/chats\/([^/]+)$/.exec(pathname)
  if (c) return { page: 'chat', id: decodeURIComponent(c[1]) }
  const m = /^\/workflow-runs\/(.+?)(\/graph)?$/.exec(pathname)
  if (m) return { page: 'workflow run', id: decodeURIComponent(m[1]), tab: m[2] ? 'graph' : 'timeline' }
  return { page: 'notfound' }
}

// workflowRunPath is the page of a workflow run, on its timeline unless tab is graph.
export function workflowRunPath(id: string, tab: WorkflowRunTab = 'timeline'): string {
  return '/workflow-runs/' + encodeURIComponent(id) + (tab === 'graph' ? '/graph' : '')
}

export function chatPath(id: string): string {
  return '/chats/' + encodeURIComponent(id)
}

export function navigate(path: string) {
  if (path === window.location.pathname) return
  window.history.pushState(null, '', path)
  window.dispatchEvent(new PopStateEvent('popstate'))
}

export function useRoute(): Route {
  const [route, setRoute] = useState(() => parseRoute(window.location.pathname))
  useEffect(() => {
    const on = () => setRoute(parseRoute(window.location.pathname))
    window.addEventListener('popstate', on)
    return () => window.removeEventListener('popstate', on)
  }, [])
  return route
}
