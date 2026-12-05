package memory_test

import (
	"testing"

	"orc/internal/core"
	"orc/internal/core/contracttest"
	"orc/internal/store/memory"
)

func TestDefinitionsContract(t *testing.T) {
	contracttest.RunDefinitionStore(t, func(*testing.T) core.DefinitionStore { return memory.NewDefinitions() })
}

func TestWorkflowRunsContract(t *testing.T) {
	contracttest.RunWorkflowRunStore(t, func(*testing.T) contracttest.WorkflowRunStore { return memory.NewWorkflowRuns() })
}

func TestNodeRunsContract(t *testing.T) {
	contracttest.RunNodeRunStore(t, func(*testing.T) core.NodeRunStore { return memory.NewNodeRuns() })
}

func TestMapsContract(t *testing.T) {
	contracttest.RunMapStore(t, func(*testing.T) core.MapStore { return memory.NewMaps() })
}

func TestJobsContract(t *testing.T) {
	contracttest.RunJobStore(t, func(*testing.T) core.JobStore { return memory.NewJobs() })
}

func TestJobEventsContract(t *testing.T) {
	contracttest.RunJobEventStore(t, func(*testing.T) core.JobEventStore { return memory.NewJobEvents() })
}

func TestAffinityContract(t *testing.T) {
	contracttest.RunAffinityStore(t, func(*testing.T) core.AffinityStore { return memory.NewAffinity() })
}

func TestSnapshotsContract(t *testing.T) {
	contracttest.RunSnapshotStore(t, func(*testing.T) core.SnapshotStore { return memory.NewSnapshots() })
}

func TestInboxContract(t *testing.T) {
	contracttest.RunInbox(t, func(*testing.T) core.Inbox { return memory.NewInbox() })
}

func TestSubscriptionsContract(t *testing.T) {
	contracttest.RunSubscriptionStore(t, func(*testing.T) core.SubscriptionStore { return memory.NewSubscriptions() })
}

func TestCursorsContract(t *testing.T) {
	contracttest.RunCursorStore(t, func(*testing.T) core.CursorStore { return memory.NewCursors() })
}

func TestChatStore(t *testing.T) {
	contracttest.RunChatStore(t, func(*testing.T) core.ChatStore { return memory.NewChats() })
}
