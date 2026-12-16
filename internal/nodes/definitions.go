package nodes

import (
	_ "embed"

	"orc/internal/core"
)

//go:embed doc/agent.md
var agentProse string

//go:embed doc/shell.md
var shellProse string

//go:embed doc/script.md
var scriptProse string

//go:embed doc/map.md
var mapProse string

//go:embed doc/async.md
var asyncProse string

//go:embed doc/wait.md
var waitProse string

//go:embed doc/end.md
var endProse string

//go:embed doc/git.push.md
var gitPushProse string

//go:embed doc/git.rebase.md
var gitRebaseProse string

//go:embed doc/git.sync-base.md
var gitSyncBaseProse string

//go:embed doc/git.tag.md
var gitTagProse string

//go:embed doc/nodes.md
var nodesProse string

// Where the node types run, as the pages say it.
const (
	whereControlPlane = "control plane"
	whereWorker       = "worker"
)

// CoreDefinitions is what the core nodes define: the nodes of the entry
// `core` of the reference dump.
func CoreDefinitions() core.Definitions {
	return core.Definitions{NodesProse: func() string { return nodesProse }, Nodes: []core.NodeDef{
		Agent{}.Definition(),
		Shell{}.Definition(),
		Script{}.Definition(),
		(&Map{}).Definition(),
		(&Async{}).Definition(),
		Wait{}.Definition(),
		End{}.Definition(),
		GitPush{}.Definition(),
		GitRebase{}.Definition(),
		GitSyncBase{}.Definition(),
		GitTag{}.Definition(),
	}}
}

// portNames returns the declared names of a definition as ports.
func portNames(d core.NodeDef) []string {
	n := d.PortNames()
	if len(n) == 0 {
		return nil
	}
	return n
}
