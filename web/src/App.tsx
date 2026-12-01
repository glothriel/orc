import { Link } from './components'
import { EdgesPage } from './pages/Edges'
import { InstancePage } from './pages/InstancePage'
import { InstancesPage } from './pages/Instances'
import { useRoute } from './router'

export function App() {
  const route = useRoute()
  return (
    <>
      <nav className="nav">
        <Link to="/" className="brand">
          orc
        </Link>
        <Link to="/">Instances</Link>
        <Link to="/edges">Edges</Link>
      </nav>
      {route.page === 'instances' && <InstancesPage />}
      {route.page === 'instance' && <InstancePage key={route.id} id={route.id} />}
      {route.page === 'edges' && <EdgesPage />}
      {route.page === 'notfound' && <main className="page muted">Not found.</main>}
    </>
  )
}
