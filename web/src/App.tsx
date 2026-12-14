import { useEffect, useState } from 'react'
import defaultIcon from './assets/default-icon.png'
import { Link } from './components'
import { WorkersPage } from './pages/Workers'
import { WorkflowRunPage } from './pages/WorkflowRunPage'
import { WorkflowRunsPage } from './pages/WorkflowRuns'
import { useRoute } from './router'
import { useUI } from './ui'

export function App() {
  const route = useRoute()
  const ui = useUI()
  const [failed, setFailed] = useState('')
  const configured = ui.icon !== '' && ui.icon !== failed
  const icon = configured ? ui.icon : defaultIcon
  useEffect(() => {
    document.title = ui.title
  }, [ui.title])
  useEffect(() => {
    let link = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
    if (!link) {
      link = document.createElement('link')
      link.rel = 'icon'
      document.head.appendChild(link)
    }
    link.href = icon
  }, [icon])
  return (
    <>
      <nav className="nav">
        <Link to="/" className="brand">
          <img className={configured ? 'brand-icon' : 'brand-icon pixelated'} src={icon} alt="" onError={() => setFailed(ui.icon)} />
          {ui.title}
        </Link>
        <Link to="/">Workflow runs</Link>
        <Link to="/workers">Workers</Link>
      </nav>
      {route.page === 'workflow runs' && <WorkflowRunsPage />}
      {route.page === 'workflow run' && <WorkflowRunPage key={route.id} id={route.id} tab={route.tab} />}
      {route.page === 'workers' && <WorkersPage />}
      {route.page === 'notfound' && <main className="page muted">Not found.</main>}
    </>
  )
}
