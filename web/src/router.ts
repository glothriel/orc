// A minimal history-API router: the app has three routes, no library.
import { useEffect, useState } from 'react'

export type Route =
  | { page: 'instances' }
  | { page: 'instance'; id: string }
  | { page: 'edges' }
  | { page: 'notfound' }

export function parseRoute(pathname: string): Route {
  if (pathname === '/' || pathname === '') return { page: 'instances' }
  if (pathname === '/edges') return { page: 'edges' }
  const m = /^\/instances\/(.+)$/.exec(pathname)
  if (m) return { page: 'instance', id: decodeURIComponent(m[1]) }
  return { page: 'notfound' }
}

export function instancePath(id: string): string {
  return '/instances/' + encodeURIComponent(id)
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
