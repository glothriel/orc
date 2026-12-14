package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"

	"orc/internal/core"
)

// MaxTags is the most matching tags of one repository a fetch reads.
const MaxTags = 200

// manifestConcurrency is how many manifest HEADs of a repository run at once.
const manifestConcurrency = 8

// watched is one watched repository of a registry.
type watched struct {
	client client
	watch  Watch
}

// Source is the core.Source of the watched repositories: one entity per
// repository, with its matching tags and their digests.
type Source struct {
	repos map[string]watched // by entity ID, <registry>/<repository>
	clock core.Clock
}

// NewSource returns the source of the watch lists of the registries; the
// proxies carry the address and credentials.
func NewSource(regs map[string]Registry, proxies map[string]*registryProxy, clock core.Clock) *Source {
	s := &Source{repos: map[string]watched{}, clock: clock}
	for name, r := range regs {
		px := proxies[name]
		if px == nil {
			continue
		}
		for _, w := range r.Watch {
			s.repos[name+"/"+w.Repository] = watched{client: client{p: px}, watch: w}
		}
	}
	return s
}

func repoRef(id string) core.EntityRef {
	return core.EntityRef{Source: Name, Kind: "repository", ID: id}
}

// Changed returns every watched repository: tags cannot be listed by time,
// so each pass fetches them all.
func (s *Source) Changed(_ context.Context, since core.PollCursor) ([]core.EntityRef, core.PollCursor, error) {
	ids := make([]string, 0, len(s.repos))
	for id := range s.repos {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	refs := make([]core.EntityRef, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, repoRef(id))
	}
	return refs, since, nil
}

// Webhook refuses: registries are polled.
func (s *Source) Webhook(context.Context, map[string][]string, []byte) ([]core.EntityRef, error) {
	return nil, fmt.Errorf("oci: webhooks are not supported: %w", core.ErrUnauthorized)
}

// Subscribed returns nothing: the repositories are polled by Changed.
func (s *Source) Subscribed([]core.Subscription) []core.EntityRef { return nil }

type tagState struct {
	Digest    string `json:"digest"`
	MediaType string `json:"media_type"`
}

type repoState struct {
	Registry   string              `json:"registry"`
	Repository string              `json:"repository"`
	Tags       map[string]tagState `json:"tags"`
}

func matches(globs []string, tag string) bool {
	if len(globs) == 0 {
		return true
	}
	for _, g := range globs {
		if ok, _ := path.Match(g, tag); ok {
			return true
		}
	}
	return false
}

// Fetch lists the tags of a repository and reads the digest of each tag
// that matches the globs. A repository the registry does not know has no
// tags.
func (s *Source) Fetch(ctx context.Context, ref core.EntityRef) (core.EntitySnapshot, error) {
	w, ok := s.repos[ref.ID]
	if !ok {
		return core.EntitySnapshot{}, fmt.Errorf("oci: %q is not a watched repository", ref.ID)
	}
	registry, _, _ := strings.Cut(ref.ID, "/")
	repo := w.watch.Repository
	st := repoState{Registry: registry, Repository: repo, Tags: map[string]tagState{}}
	all, err := w.client.listTags(ctx, repo)
	var re *registryError
	if errors.As(err, &re) && re.Status == 404 && re.has("NAME_UNKNOWN") {
		all, err = nil, nil
	}
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	var tags []string
	for _, t := range all {
		if matches(w.watch.Tags, t) {
			tags = append(tags, t)
		}
	}
	if len(tags) > MaxTags {
		return core.EntitySnapshot{}, fmt.Errorf("oci: %s has %d matching tags, more than %d; narrow the tags globs of its watch entry (plugins.oci.registries.%s.watch)", ref.ID, len(tags), MaxTags, registry)
	}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		firstErr error
		sem      = make(chan struct{}, manifestConcurrency)
	)
	for _, t := range tags {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			d, mt, err := w.client.manifestHead(ctx, repo, t)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			st.Tags[t] = tagState{Digest: d, MediaType: mt}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return core.EntitySnapshot{}, firstErr
	}
	data, err := convert[map[string]any](st)
	if err != nil {
		return core.EntitySnapshot{}, err
	}
	return core.EntitySnapshot{Ref: ref, Data: data, TakenAt: s.clock.Now()}, nil
}

func convert[T any](v any) (T, error) {
	var out T
	b, err := json.Marshal(v)
	if err != nil {
		return out, fmt.Errorf("snapshot: %w", err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("snapshot: %w", err)
	}
	return out, nil
}
