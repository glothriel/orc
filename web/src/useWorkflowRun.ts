// Live workflow run detail: the stream subscription is made first, the snapshot is
// loaded at mount and again on every (re)connect; events that arrive while the snapshot is
// loading are applied on top of it, so no change is lost.
import { useEffect, useRef, useState } from 'react'
import { subscribe } from './stream.ts'
import { type WorkflowRun, type WorkflowRunDetail, type MapExpansion, type NodeRun, type State, enc, getJSON } from './api.ts'

type Change =
  | { kind: 'node_run'; data: NodeRun }
  | { kind: 'state'; data: State }
  | { kind: 'map'; data: MapExpansion }
  | { kind: 'workflow run'; data: WorkflowRun }

export function apply(d: WorkflowRunDetail, c: Change): WorkflowRunDetail {
  switch (c.kind) {
    case 'node_run': {
      const runs = d.node_runs.filter((r) => !(r.node === c.data.node && r.number === c.data.number))
      return { ...d, node_runs: [...runs, c.data] }
    }
    case 'state':
      return { ...d, state: c.data }
    case 'map': {
      const maps = d.maps.filter((m) => m.node !== c.data.node)
      return { ...d, maps: [...maps, c.data] }
    }
    case 'workflow run':
      // the stream carries the stored workflow run; keep what the CP derives
      // when it serves one (attention, links, title)
      return { ...d, workflow_run: { ...d.workflow_run, ...c.data } }
  }
}

// shouldPoll says whether the detail needs the 5 s refresh: the workflow run
// runs or any async child still runs (also after the parent has ended).
export function shouldPoll(d: WorkflowRunDetail | null): boolean {
  return !!d && (d.workflow_run.status === 'running' || (d.asyncs ?? []).some((c) => c.status === 'running'))
}

export function useWorkflowRun(id: string): { detail: WorkflowRunDetail | null; error: string; live: boolean } {
  const [detail, setDetail] = useState<WorkflowRunDetail | null>(null)
  const [error, setError] = useState('')
  const [live, setLive] = useState(false)
  const runningRef = useRef(false)
  const running = shouldPoll(detail)
  useEffect(() => {
    runningRef.current = running
  }, [running])

  useEffect(() => {
    let closed = false
    let pending: Change[] | null = null
    let ctl: AbortController | null = null
    const load = () => {
      ctl?.abort()
      ctl = new AbortController()
      pending = []
      getJSON<WorkflowRunDetail>(`/api/workflow-runs/${enc(id)}`, ctl.signal)
        .then((snap) => {
          if (closed) return
          const buffered = pending ?? []
          pending = null
          setDetail(buffered.reduce(apply, snap))
          setError('')
        })
        .catch((e: Error) => {
          if (!closed && e.name !== 'AbortError') setError(e.message)
        })
    }
    // load at mount: Firefox may delay `open`; onopen reloads after the
    // server has subscribed, so no event is lost
    load()
    // the stream does not cover map or async children: poll while running
    const timer = window.setInterval(() => {
      if (!closed && runningRef.current) load()
    }, 5000)
    const kinds = ['node_run', 'state', 'map', 'workflow run']
    const unsubscribe = subscribe(`workflow_run:${id}`, {
      onOpen: () => {
        setLive(true)
        load()
      },
      onError: () => setLive(false),
      onMessage: (m) => {
        if (!kinds.includes(m.event)) return
        const kind = m.event as Change['kind']
        const c = { kind, data: m.data } as Change
        if (pending) pending.push(c)
        else setDetail((d) => (d ? apply(d, c) : d))
        // a child's attention is not pushed: refetch when state or map change
        if (kind === 'state' || kind === 'map') load()
      },
    })
    return () => {
      closed = true
      window.clearInterval(timer)
      ctl?.abort()
      unsubscribe()
    }
  }, [id])

  return { detail, error, live }
}
