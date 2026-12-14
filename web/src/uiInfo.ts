// UIInfo is the answer of GET /api/ui: the title and the icon URL (empty for the default icon).
export type UIInfo = { title: string; icon: string }

export const defaultUI: UIInfo = { title: 'orc', icon: '' }

// normalizeUI fills what /api/ui left empty with the defaults.
export function normalizeUI(ui: Partial<UIInfo> | undefined): UIInfo {
  return { title: ui?.title || defaultUI.title, icon: ui?.icon || defaultUI.icon }
}
