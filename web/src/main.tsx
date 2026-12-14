import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import './styles.css'
import { App } from './App'
import { mockEnabled } from './mock/enabled'

// the mock backend exists only in the dev server: the production build drops
// this branch and the dynamic import with it
if (import.meta.env.DEV && mockEnabled()) await import('./mock')

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
