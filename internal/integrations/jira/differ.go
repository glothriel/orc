package jira

import (
	"fmt"
	"time"

	"orc/internal/core"
)

// Event types of issues.
const (
	EventLabelAdded    = "jira.label_added"
	EventLabelRemoved  = "jira.label_removed"
	EventStatusChanged = "jira.status_changed"
	EventCommentAdded  = "jira.comment_added"
)

// Differ computes issue events from two snapshots; the data of every
// event carries the issue key, summary and description. On the first read
// labels are compared with the empty set and comments and the status are
// a baseline without events.
type Differ struct {
	botAccountID string
}

// NewDiffer returns the differ; botAccountID marks the actor as a bot.
func NewDiffer(botAccountID string) *Differ { return &Differ{botAccountID: botAccountID} }

// Diff returns the events between prev (nil on the first read) and cur.
func (d *Differ) Diff(prev *core.EntitySnapshot, cur core.EntitySnapshot) ([]core.Event, error) {
	c, err := convert[issueState](cur.Data)
	if err != nil {
		return nil, err
	}
	var p issueState
	if prev != nil {
		if p, err = convert[issueState](prev.Data); err != nil {
			return nil, err
		}
	}
	subject := "jira:" + c.Issue
	taken := cur.TakenAt.UTC().Format(time.RFC3339Nano)
	newEvent := func(typ, id string, a core.Actor, extra map[string]any) core.Event {
		data := map[string]any{"issue": c.Issue, "summary": c.Summary, "description": c.Description}
		for k, v := range extra {
			data[k] = v
		}
		return core.Event{Type: typ, Subject: subject, Data: data, At: cur.TakenAt,
			Actor:     a,
			DedupeKey: fmt.Sprintf("%s:%s:%s", subject, typ, id)}
	}
	var out []core.Event
	had, has := set(p.Labels), set(c.Labels)
	for _, l := range c.Labels {
		if !had[l] {
			out = append(out, newEvent(EventLabelAdded, l+"@"+taken, core.Actor{}, map[string]any{"label": l}))
		}
	}
	for _, l := range p.Labels {
		if !has[l] {
			out = append(out, newEvent(EventLabelRemoved, l+"@"+taken, core.Actor{}, map[string]any{"label": l}))
		}
	}
	if prev == nil {
		return out, nil
	}
	if p.Status != c.Status {
		out = append(out, newEvent(EventStatusChanged, c.Status+"@"+taken, core.Actor{}, map[string]any{"from": p.Status, "to": c.Status}))
	}
	known := map[string]bool{}
	for _, cm := range p.Comments {
		known[cm.ID] = true
	}
	for _, cm := range c.Comments {
		if !known[cm.ID] {
			out = append(out, newEvent(EventCommentAdded, cm.ID, d.author(cm), map[string]any{"comment_id": cm.ID, "body": cm.Body}))
		}
	}
	return out, nil
}

// author is the actor of a comment; a comment written by orc counts as a
// bot even when orc posts with a person's account.
func (d *Differ) author(cm comment) core.Actor {
	login := cm.Author.Login
	return core.Actor{Login: login, Bot: cm.Orc || (d.botAccountID != "" && login == d.botAccountID)}
}

func set(list []string) map[string]bool {
	m := map[string]bool{}
	for _, s := range list {
		m[s] = true
	}
	return m
}

// eventTypes are the event types the differ emits.
func eventTypes() []string {
	return []string{EventLabelAdded, EventLabelRemoved, EventStatusChanged, EventCommentAdded}
}
