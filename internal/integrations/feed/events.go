package feed

import "orc/internal/core"

func eventDefs() []core.EventDef {
	return []core.EventDef{{
		Type:    EventItem,
		Summary: "A configured feed has an item it did not have at the previous poll.",
		Data: []core.Field{
			{Name: "feed", Type: "string", Meaning: "the name of the feed in `plugins.feed.feeds`"},
			{Name: "id", Type: "string", Meaning: "the id of the item: the RSS `guid` or Atom `id`, else its link, else a hash of title and date"},
			{Name: "title", Type: "string", Meaning: "the title"},
			{Name: "link", Type: "string", Meaning: "the link of the item"},
			{Name: "published", Type: "string", Meaning: "the published time (else the updated time, else the time of the poll that saw the item), RFC 3339 UTC"},
			{Name: "author", Type: "string", Meaning: "the author; empty when the feed gives none"},
			{Name: "categories", Type: "list of string", Meaning: "the categories"},
		},
		Prose: prose("events/" + EventItem),
	}}
}
