package feed

import "orc/internal/core"

func nodeDefList() []core.NodeDef {
	return []core.NodeDef{{
		Type:    "feed.items",
		Summary: "Reads the items of a configured feed, live.",
		Where:   "control plane",
		Keys: []core.Key{
			{Name: "feed", Kind: core.KindString, Required: true, Templated: true, Meaning: "the name of the feed in `plugins.feed.feeds`"},
			{Name: "since", Kind: core.KindString, Templated: true, Meaning: "an RFC 3339 time: only items published or updated at or after it; items without a time are left out. Default: all items"},
			{Name: "id", Kind: core.KindString, Templated: true, Meaning: "only the item with this id"},
			{Name: "limit", Kind: core.KindAny, Templated: true, Default: "50", Meaning: "the most items returned, 1 to 200"},
		},
		Ports: []core.Port{
			{Name: "done", When: "the feed is read, also when no item matches"},
			{Name: "failed", When: "the feed is unknown or could not be read"},
		},
		Outputs: []core.Field{
			{Name: "items", Type: "list", Meaning: "`{id, title, link, published, updated, author, categories, summary, content}` of each item, newest first; times are RFC 3339 UTC"},
			{Name: "truncated", Type: "bool", Meaning: "true when more items match than `limit`"},
			{Name: "error", Type: "string", Meaning: "why the node failed, when it did"},
		},
		Prose: prose("feed.items"),
	}}
}
