// UILink is one entry of the plugin UI metadata served on /api/plugins/ui.
export type UILink = { system: string; kind?: string; label: string; icon: string[] }
export type PluginUI = { version: number; links: UILink[] }

// findLinkIcon returns the entry of a system and kind, or undefined when the
// metadata is absent or has no such entry.
export function findLinkIcon(ui: PluginUI | undefined, system?: string, kind?: string): UILink | undefined {
  return ui?.links?.find((l) => l.system === (system ?? '') && (l.kind ?? '') === (kind ?? ''))
}
