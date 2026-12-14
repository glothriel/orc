// The rules of a menu: from its open state and an event to the next open state.
export type MenuEvent = 'toggle' | 'escape' | 'outside' | 'select'

export function nextOpen(open: boolean, event: MenuEvent): boolean {
  switch (event) {
    case 'toggle':
      return !open
    default:
      // escape, a click outside and the choice of an item close it
      return false
  }
}
