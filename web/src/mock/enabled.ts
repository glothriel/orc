// Whether the dev server serves the UI from fixtures. ?mock=1 stores the flag
// in the tab's sessionStorage, ?mock=0 clears it, no parameter keeps it.
// This file is the only one of src/mock imported statically.
const KEY = 'orc-mock'

export function mockEnabled(): boolean {
  const param = new URLSearchParams(window.location.search).get('mock')
  if (param === '1') window.sessionStorage.setItem(KEY, '1')
  else if (param === '0') window.sessionStorage.removeItem(KEY)
  return window.sessionStorage.getItem(KEY) === '1'
}
