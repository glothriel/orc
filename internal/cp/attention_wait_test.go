package cp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/core"
)

type fakeDescriber struct{}

func (fakeDescriber) DescribeEvent(f core.EventFilter) (core.EventDescription, bool) {
	switch f.Type {
	case "x.review":
		return core.EventDescription{What: "a review", Target: "o/r#1", Link: &core.Link{URL: "u"}}, true
	case "x.comment":
		return core.EventDescription{What: "a comment", Target: "o/r#1"}, true
	case "x.merge":
		return core.EventDescription{What: "a merge", Target: "o/r#1"}, true
	}
	return core.EventDescription{}, false
}

func TestDescribeWait(t *testing.T) {
	ds := []core.EventDescriber{fakeDescriber{}}
	require.Nil(t, describeWait(ds, nil))
	got := describeWait(ds, []core.EventFilter{{Type: "x.review"}, {Type: "x.comment"}, {Type: "x.merge"}})
	require.Equal(t, "a review, a comment or a merge on o/r#1", got.Text)
	require.Equal(t, "u", got.Link.URL)
	got = describeWait(ds, []core.EventFilter{{Type: "x.review"}, {Type: "y.thing"}})
	require.Equal(t, "a review on o/r#1 or an event y.thing", got.Text)
	got = describeWait(nil, []core.EventFilter{{Type: "y.thing"}})
	require.Equal(t, "an event y.thing", got.Text)
	require.Nil(t, got.Link)
}
