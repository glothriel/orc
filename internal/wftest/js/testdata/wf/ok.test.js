const { edge } = require("./fakes.js");
describe("flow", () => {
  test("merges after go", () => {
    const r = runWorkflow("flow", {
      input: { target: "lint" },
      fakes: [edge, fake.emit({ type: "go" }, { after: "deploy#1" })],
    });
    expect(r.status).toBe("success");
    expect(r.path()).toEqual(["lint", "deploy", "wait", "done"]);
    expect(r.count("lint")).toBe(1);
    expect(r.visited("late")).toBe(false);
    expect(r.output("deploy")).toEqual({ url: "u" });
    expect(r.calls("lint")[0].params.cmd).toBe("make lint");
    expect(r.emitted[0].type).toBe("go");
    expect(r.nodeRuns[0].port).toBe("pass");
  });
  test("retries with a sequence", () => {
    const r = runWorkflow("flow", {
      input: { target: "x" },
      fakes: [[edge], fake.job("lint", fake.sequence({ port: "fail" }, (job) => ({ port: "pass", output: { n: job.number } }))),
              fake.node("deploy", fake.sequence(fake.fail("boom"))), ],
    });
    expect(r.path()).toEqual(["lint", "lint", "deploy", "bad"]);
    expect(r.status).toBe("failed");
    expect(r.output("lint", 2)).toEqual({ n: 2 });
    expect(r.nodeRuns[2].error).toContain("boom");
  });
  test("node function sees the node run", () => {
    const r = runWorkflow("solo", { fakes: [fake.node("deploy", (c) => ({ port: "ok", output: { who: c.node + c.number } }))] });
    expect(r.output("deploy")).toEqual({ who: "deploy1" });
  });
  test("a stall is read", () => {
    const r = runWorkflow("flow", { input: { target: "lint" }, fakes: [edge] });
    expect(r.stalled.node).toBe("wait");
    expect(r.stalled.events).toEqual(["go"]);
  });
  test("events at start", () => {
    const r = runWorkflow("flow", { input: { target: "lint" }, fakes: [edge], events: [{ type: "go" }] });
    expect(r.status).toBe("success");
  });
});
