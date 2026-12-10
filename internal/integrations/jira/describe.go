package jira

import (
	"orc/internal/core"
)

// EventDescriptions describes the jira.* event filters.
type EventDescriptions struct{ links SubjectLinks }

// NewEventDescriptions returns the event descriptions of the Jira at baseURL.
func NewEventDescriptions(baseURL string) EventDescriptions {
	return EventDescriptions{links: NewSubjectLinks(baseURL)}
}

// eventWhat is the words for an event type of the plugin; ok is false for
// others.
func eventWhat(typ string) (string, bool) {
	switch typ {
	case EventCommentAdded:
		return "a comment", true
	case EventStatusChanged:
		return "a status change", true
	case EventLabelAdded:
		return "a label", true
	case EventLabelRemoved:
		return "a label removal", true
	}
	return "", false
}

// matchKey returns the issue key of a filter's match: the "issue" value, else
// the "subject" value of the form jira:KEY. A value counts when it is a valid
// key string or a list of exactly one.
func matchKey(match map[string]any) (string, bool) {
	if v, set := match["issue"]; set {
		return matchValueKey(v, "")
	}
	if v, set := match["subject"]; set {
		return matchValueKey(v, SourceName+":")
	}
	return "", false
}

func matchValueKey(v any, prefix string) (string, bool) {
	var s string
	switch x := v.(type) {
	case string:
		s = x
	case []any:
		if len(x) != 1 {
			return "", false
		}
		var ok bool
		if s, ok = x[0].(string); !ok {
			return "", false
		}
	case []string:
		if len(x) != 1 {
			return "", false
		}
		s = x[0]
	default:
		return "", false
	}
	if len(s) < len(prefix) || s[:len(prefix)] != prefix {
		return "", false
	}
	key := s[len(prefix):]
	return key, issueKey.MatchString(key)
}

// DescribeEvent describes a filter of a jira event type. The target is the
// issue key of the filter's match, empty without a usable one.
func (e EventDescriptions) DescribeEvent(f core.EventFilter) (core.EventDescription, bool) {
	what, ok := eventWhat(f.Type)
	if !ok {
		return core.EventDescription{}, false
	}
	d := core.EventDescription{What: what}
	if key, ok := matchKey(f.Match); ok {
		if l, ok := e.links.SubjectLink(SourceName + ":" + key); ok {
			d.Target = key
			d.Link = &l
		}
	}
	return d, true
}
