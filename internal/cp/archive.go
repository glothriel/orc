package cp

import (
	"context"
	"fmt"

	"orc/internal/core"
)

// ArchiveService archives finished root workflow runs together with their
// nested descendants, and brings them back.
type ArchiveService struct {
	reader core.WorkflowRunReader
	writer core.WorkflowRunArchiveWriter
}

// NewArchiveService returns an ArchiveService.
func NewArchiveService(r core.WorkflowRunReader, w core.WorkflowRunArchiveWriter) *ArchiveService {
	return &ArchiveService{reader: r, writer: w}
}

// Archive marks a finished root and all its descendants archived. A
// running root or a child gives core.ErrNotArchivable, an unknown ID
// core.ErrNotFound. Archiving an archived root changes nothing.
func (a *ArchiveService) Archive(ctx context.Context, id string) error {
	return a.set(ctx, id, true)
}

// Unarchive clears the flag of a root and all its descendants. A child
// gives core.ErrNotArchivable.
func (a *ArchiveService) Unarchive(ctx context.Context, id string) error {
	return a.set(ctx, id, false)
}

func (a *ArchiveService) set(ctx context.Context, id string, archived bool) error {
	root, err := a.reader.Get(ctx, id)
	if err != nil {
		return err
	}
	if root.ParentID != "" {
		return fmt.Errorf("workflow run %s is a child: %w", id, core.ErrNotArchivable)
	}
	if archived && root.Status == core.WorkflowRunRunning {
		return fmt.Errorf("workflow run %s is running: %w", id, core.ErrNotArchivable)
	}
	children, err := a.reader.List(ctx, core.WorkflowRunFilter{ChildrenOnly: true})
	if err != nil {
		return err
	}
	byParent := map[string][]string{}
	for _, c := range children {
		byParent[c.ParentID] = append(byParent[c.ParentID], c.ID)
	}
	ids := []string{id}
	for i := 0; i < len(ids); i++ {
		ids = append(ids, byParent[ids[i]]...)
	}
	return a.writer.SetArchived(ctx, ids, archived)
}
