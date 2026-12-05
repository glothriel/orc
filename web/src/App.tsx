import { Link } from './components'
import { ChatPage } from './pages/ChatPage'
import { ChatsPage } from './pages/Chats'
import { EdgesPage } from './pages/Edges'
import { WorkflowRunPage } from './pages/WorkflowRunPage'
import { WorkflowRunsPage } from './pages/WorkflowRuns'
import { useRoute } from './router'

export function App() {
  const route = useRoute()
  return (
    <>
      <nav className="nav">
        <Link to="/" className="brand">
          orc
        </Link>
        <Link to="/">Workflow runs</Link>
        <Link to="/chats">Chats</Link>
        <Link to="/edges">Edges</Link>
      </nav>
      {route.page === 'workflow runs' && <WorkflowRunsPage />}
      {route.page === 'workflow run' && <WorkflowRunPage key={route.id} id={route.id} tab={route.tab} />}
      {route.page === 'edges' && <EdgesPage />}
      {route.page === 'chats' && <ChatsPage />}
      {route.page === 'chat' && <ChatPage key={route.id} id={route.id} />}
      {route.page === 'notfound' && <main className="page muted">Not found.</main>}
    </>
  )
}
