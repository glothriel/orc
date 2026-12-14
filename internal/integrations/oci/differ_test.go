package oci

import (
	"testing"
	"time"

	"orc/internal/core"
)

func snap(tags map[string]string) core.EntitySnapshot {
	ts := map[string]tagState{}
	for t, d := range tags {
		ts[t] = tagState{Digest: d, MediaType: "m"}
	}
	data, _ := convert[map[string]any](repoState{Registry: "r", Repository: "team/app", Tags: ts})
	return core.EntitySnapshot{Data: data, TakenAt: time.Unix(5, 0)}
}

func TestDiffer(t *testing.T) {
	d := NewDiffer()
	base := snap(map[string]string{"v1": "sha256:a"})
	if ev, err := d.Diff(nil, base); err != nil || len(ev) != 0 {
		t.Fatalf("baseline: %v %v", ev, err)
	}
	if ev, _ := d.Diff(&base, snap(map[string]string{"v1": "sha256:a"})); len(ev) != 0 {
		t.Errorf("unchanged: %v", ev)
	}
	ev, err := d.Diff(&base, snap(map[string]string{"v1": "sha256:a", "v2": "sha256:b"}))
	if err != nil || len(ev) != 1 {
		t.Fatalf("new: %v %v", ev, err)
	}
	e := ev[0]
	if e.Type != "oci.tagged" || e.Subject != "oci:r/team/app" || e.DedupeKey != "oci:r/team/app:oci.tagged:v2@sha256:b" ||
		e.Data["tag"] != "v2" || e.Data["digest"] != "sha256:b" || e.Data["media_type"] != "m" || e.Data["registry"] != "r" || e.Data["repository"] != "team/app" {
		t.Errorf("event %+v", e)
	}
	if _, ok := e.Data["previous_digest"]; ok {
		t.Error("new tag has previous_digest")
	}
	ev, _ = d.Diff(&base, snap(map[string]string{"v1": "sha256:c"}))
	if len(ev) != 1 || ev[0].Data["previous_digest"] != "sha256:a" || ev[0].Data["digest"] != "sha256:c" {
		t.Errorf("moved: %+v", ev)
	}
	empty := snap(nil)
	if ev, _ := d.Diff(&empty, base); len(ev) != 1 {
		t.Errorf("first tag after empty baseline: %v", ev)
	}
}
