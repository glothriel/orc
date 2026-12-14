const { edge } = require("./fakes/edge.js");

describe("ship", () => {
  test("happy path: merged", () => {
    const r = runWorkflow("ship", {
      input: { target: "lint", issue: "o/r#1" },
      fakes: [edge, fake.emit({ type: "github.pr_merged" }, { after: "announce#1" })],
    });
    expect(r.status).toBe("success");
    expect(r.path()).toEqual(["lint", "announce", "wait-review", "done"]);
    expect(r.calls("lint")[0].params.cmd).toBe("make lint");
  });

  test("retry loop and budget", () => {
    const r = runWorkflow("ship", {
      input: { target: "lint", issue: "o/r#1" },
      fakes: [fake.job("lint", { port: "fail" })],
    });
    expect(r.status).toBe("failed");
    expect(r.count("lint")).toBe(3);
    expect(r.path()).toEqual(["lint", "lint", "lint", "bad"]);
  });

  test("a retry that passes", () => {
    const r = runWorkflow("ship", {
      input: { target: "lint", issue: "o/r#1" },
      fakes: [edge, fake.job("lint", fake.sequence({ port: "fail" }, { port: "pass" })), fake.emit({ type: "github.pr_merged" }, { after: "announce#1" })],
    });
    expect(r.path()).toEqual(["lint", "lint", "announce", "wait-review", "done"]);
  });

  test("failure of a node", () => {
    const r = runWorkflow("ship", {
      input: { target: "lint", issue: "o/r#1" },
      fakes: [edge, fake.node("announce", fake.fail("no access"))],
    });
    expect(r.status).toBe("failed");
    expect(r.nodeRuns[1].error).toContain("no access");
  });

  test("timeout of the review", (t) => {
    const r = runWorkflow("ship", { input: { target: "lint", issue: "o/r#1" }, fakes: [edge] });
    expect(r.stalled.node).toBe("wait-review");
    expect(r.stalled.events).toEqual(["github.pr_merged"]);
    t.clock.advance("48h");
    expect(r.status).toBe("failed");
    expect(r.path()).toEqual(["lint", "announce", "wait-review", "late"]);
  });

  test("events at start", () => {
    const r = runWorkflow("ship", {
      input: { target: "lint", issue: "o/r#1" },
      fakes: [edge],
      events: [{ type: "github.pr_merged" }],
    });
    expect(r.status).toBe("success");
  });
});
