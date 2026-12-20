# Testing workflows

A **workflow test** runs one workflow on the real engine, offline: no control
plane, edges, sandboxes, GitHub or Jira. The nodes and jobs that have side
effects are replaced by fakes; the test then asserts which node runs happened,
their ports, the status of the workflow run, its variables and its failure.
Tests are written in JavaScript.

```sh
orc test path/to/workflows            # every *.test.js under the directory, recursively
orc test workflows/pr.test.js tests/  # files and directories
```

`orc test --config orc.yaml <path>...` registers the node and event types of the
plugins, extensions and script plugins that `orc.yaml` configures, as
`orc validate --config` does, so a test can run a workflow that uses an
extension or script plugin node. Without `--config` every bundled plugin is
registered and configured extensions and script plugins are unknown. A missing
or invalid config fails with `test: <cause>` before any test runs.

`orc test` needs at least one file or directory. It prints one line per test
and a summary (`N passed, M failed`), and exits 1 when a test fails, a test file
does not load or no `*.test.js` file is found.

## Files

- Test files are named `*.test.js`. Every other `.js` file is a shared file.
- The workflows are the `.yaml` and `.yml` files next to or under the given
  paths. `orc validate` and `workflows_dir` read only those, so `.js` files may
  sit beside the workflows.
- A test file loads a shared file with `require("./relative.js")` (CommonJS:
  `module.exports` and `exports`). Paths are relative to the requiring file,
  files are cached for one `orc test`, nothing outside the common root of the
  given paths can be loaded, and there is no `node_modules`.

## Structure

```js
describe("pr-flow", () => {
  test("merges after approval", (t) => {
    // ...
  });
});
```

`describe(name, fn)` groups tests; `test(name, fn)` runs `fn(t)`. Tests run in
file order and share no state. `t.clock` is the fake clock of the test.

## `runWorkflow(name, options)`

Loads the workflow `name`, validates it as `orc validate` does and runs it with
the real `script`, `end`, `wait`, `map` and `async` nodes, the real event waiter and
router and in-memory stores. The clock is fake: no wall time passes.

| Option | Meaning |
|---|---|
| `input` | the input of the workflow run |
| `subject` | the subject, for example `"github:o/r#12"` |
| `events` | events delivered at the start: `[{type: "go", data: {...}}]` |
| `fakes` | fakes (below); arrays nest, so a shared array is one item |
| `maxSteps` | the step limit; reaching it fails the test and names the node |

The result:

| Member | Meaning |
|---|---|
| `status` | `success`, `failed`, or `running` while the workflow run is stalled |
| `failure` | the `failure` variable of an escalation |
| `vars` | the variables at the end |
| `nodeRuns` | the node runs in order: `node`, `number`, `port`, `output`, `error`, `params` |
| `path()` | the node ids of the node runs in order |
| `visited(node)`, `count(node)` | whether and how many node runs the node had |
| `output(node, n?)` | the output of node run `n` of the node (the last by default) |
| `calls(node)` | what the fakes of the node received, one entry per node run |
| `emitted` | the events published by fakes |
| `children` | the child workflow runs of `map` and `async` nodes, with the same members |
| `stalled` | `null`, or `{node, number, events}`: the node run the workflow run waits in and the event types it waits for |

## Fakes

A node of a type other than `end`, `script`, `wait`, `map` and `async` that has no fake
fails the test (`no fake for node deploy (github.merge)`): a test never reaches
an outside system, plugin node types included.

| Fake | Meaning |
|---|---|
| `fake.node(id, behavior)` | replaces one node; wins over `fake.type` |
| `fake.type(type, behavior)` | replaces every node of the type, for example `"github.comment"` |
| `fake.job(nodeOrType, behavior)` | replaces the job of a node or a node type that runs jobs (`shell`, `agent`, `git.*`); the real node runs, so its templates, prompt and result parsing are tested. A job fake of an `agent` node answers with a session and a worker, so a node with `session: continue(node)` runs and `calls(...)` shows its request; only `session_id` can be overridden, in the behavior's `output` |
| `fake.sequence(a, b, ...)` | one behavior per node run number; the last repeats |
| `fake.fail(message)` | the node run fails with the message |
| `fake.emit(event, {after})` | publishes the event when the node run `"<node>#<n>"` ends |
| `fake.emit(event, {whenWaiting})` | publishes the event when the `wait` node run `"<node>#<n>"` subscribes |

The inner node of an `async` node keeps its id in the child workflow run, so `fake.job("qa", ...)` fakes the job of the inner agent `qa`. Every child is a new workflow run, so its node runs are numbered from 1: a fake that must answer differently per child counts its calls itself.

A **behavior** is a literal `{port, output, vars}`, a function returning one, or
a `fake.sequence`. A node function gets `{node, number, params, input, vars,
outputs}`. A job function gets the evaluated job `{kind, params, node, number}`
and a job behavior returns `{status, port, output, error}`. A node behavior may
also return `emit: [event...]`. A fake cannot take a port the node does not
have: the node keeps its real ports and validation.

`t.clock.advance("14d")` moves the clock and fires the timeouts of waits; the
workflow run goes on and `result.status` shows the new state. The duration is
written as in a workflow (`14d`, `1h30m`, `48h`) or is a number of
milliseconds; `0` advances by nothing, and a negative or invalid duration
throws `t.clock.advance: invalid duration`.

## Assertions

`expect(value)` with `toBe`, `toEqual` (deep), `toContain`, `toMatchObject`,
`toBeTruthy`, `toThrow`, and `.not` before any of them. A failed assertion
fails only its test and names the expected and the received value.

## Patterns

- **Happy path**: `fake.node` or `fake.type` with ports; assert `status` and `path()`.
- **Failure**: `fake.node(id, fake.fail("boom"))`; assert `status` and `nodeRuns[i].error`.
- **Retry loop**: `fake.sequence({port: "fail"}, {port: "pass"})`; assert `count(node)`.
- **Budget**: let the node fail until its budget is spent (the node run after the last allowed one leaves through `exhausted`); assert that with `path()`.
- **Wait**: feed it with `events` or `fake.emit`.
- **Timeout**: run without the event, read `stalled`, call `t.clock.advance("48h")`, assert the new `path()`.
- **Prompt**: `fake.job("agent-node", ...)`, then `calls("agent-node")[0].params.prompt_parts.node`.
- **Shared fakes**: put them in a `.js` file and `require` it.

A workflow run that cannot go on (a `wait` with neither a matching event nor a
timeout) ends `runWorkflow` with `stalled` set. The test fails unless it reads
`stalled`, so nothing hangs.

## Example

The files are in [examples/workflow-tests](https://github.com/glothriel/orc/tree/master/examples/workflow-tests)
and run in the Go tests of `cmd/orc`.

`fakes/edge.js`, shared by the tests:

```js
exports.edge = [
  fake.type("github.comment", { port: "done" }),
  fake.job("shell", (job) => ({ port: job.params.cmd.includes("lint") ? "pass" : "fail" })),
];
```

`ship.test.js`:

```js
const { edge } = require("./fakes/edge.js");

describe("ship", () => {
  test("happy path: merged", () => {
    const r = runWorkflow("ship", {
      input: { target: "lint", issue: "o/r#1" },
      fakes: [edge, fake.emit({ type: "github.pr_merged" }, { after: "announce#1" })],
    });
    expect(r.status).toBe("success");
    expect(r.path()).toEqual(["lint", "announce", "wait-review", "done"]);
  });

  test("timeout of the review", (t) => {
    const r = runWorkflow("ship", { input: { target: "lint", issue: "o/r#1" }, fakes: [edge] });
    expect(r.stalled.node).toBe("wait-review");
    t.clock.advance("48h");
    expect(r.status).toBe("failed");
  });
});
```

See [Workflows](workflows.md) for the workflow file and [nodes](reference/nodes/README.md)
for the node types.
