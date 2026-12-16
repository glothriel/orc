// AsyncDots is the badge of an async node in HTML (Steps, node panel): an icon
// and one dot per child workflow run, oldest first, +N past 8, one gray dot
// when the node never ran. The graph draws the same in SVG (AsyncBadge).
import { asyncDots } from './nodeRuns'

export function AsyncDots({ states }: { states: string[] }) {
  const { shown, more } = asyncDots(states)
  return (
    <span className="async-dots" title={states.length ? `child workflow runs: ${states.join(', ')}` : 'async node: no child workflow run yet'}>
      <svg width="14" height="12" viewBox="0 0 14 12"><path d="M3,2 v4 h6 M6.5,3.5 l2.5,2.5 -2.5,2.5" fill="none" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" strokeLinejoin="round" /></svg>
      {shown.map((s, i) => <i key={i} className={'st-' + s} />)}
      {more > 0 && <span>+{more}</span>}
    </span>
  )
}
