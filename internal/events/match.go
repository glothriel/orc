package events

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"orc/internal/core"
)

// Match keys with a special meaning.
const (
	matchAuthor  = "author"
	matchSubject = "subject"
	authorHumans = "humans"
)

// Matches reports whether an event satisfies every key of match:
// author: humans means a non-bot, trusted actor (any other author value is
// compared with the actor login), subject is compared with the event
// subject and every other key with event.data[key] (a missing key does
// not match); a list in match accepts any of its elements.
func Matches(match map[string]any, ev core.Event) bool {
	for k, want := range match {
		var got any
		switch k {
		case matchAuthor:
			if want == authorHumans {
				if ev.Actor.Bot || ev.Actor.Untrusted {
					return false
				}
				continue
			}
			got = ev.Actor.Login
		case matchSubject:
			got = ev.Subject
		default:
			got = ev.Data[k]
		}
		if !matchValue(want, got) {
			return false
		}
	}
	return true
}

// scanFrom returns where the inbox scans of a wait start: req.Since, or
// the start of the workflow run when a filter is Whole.
func scanFrom(req core.WaitRequest) time.Time {
	for _, f := range req.Events {
		if f.Whole && !req.RunStartedAt.IsZero() && req.RunStartedAt.Before(req.Since) {
			return req.RunStartedAt
		}
	}
	return req.Since
}

// Accepts reports whether a subscription receives an event: the
// subscription has a filter of its type that matches, At is not before
// Since, it is not excluded (already consumed), and a directed event
// (Event.WorkflowRun) is for the subscription's workflow run.
func Accepts(sub core.Subscription, ev core.Event) bool {
	if ev.WorkflowRun != "" && ev.WorkflowRun != sub.WorkflowRunID {
		return false
	}
	f, ok := sub.Filter(ev.Type)
	return ok && (f.Whole || !ev.At.Before(sub.Since)) && !slices.Contains(sub.Exclude, ev.DedupeKey) && Matches(f.Match, ev)
}

func matchValue(want, got any) bool {
	if list, ok := want.([]any); ok {
		for _, w := range list {
			if equalJSON(w, got) {
				return true
			}
		}
		return false
	}
	return equalJSON(want, got)
}

// equalJSON compares values by their JSON form, so 12 equals 12.0.
func equalJSON(a, b any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(ja) == string(jb)
}

// toJSONMap returns the JSON form of v as a map (the event in input and
// expressions).
func toJSONMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return m, nil
}
