test("unknown workflow", () => { runWorkflow("nope"); });
test("bad fake", () => { runWorkflow("solo", { fakes: [{}] }); });
test("behavior throws", () => { runWorkflow("solo", { fakes: [fake.node("deploy", () => { throw new Error("oops"); })] }); });
test("no run before advance", (t) => { t.clock.advance("1m"); });
test("session isolated", () => {
  const a = runWorkflow("solo", { fakes: [fake.type("deploy", { port: "ok" })] });
  const b = runWorkflow("solo", { fakes: [fake.type("deploy", { port: "failed" })] });
  expect(a.nodeRuns[0].port).toBe("ok");
  expect(b.nodeRuns[0].port).toBe("failed");
});
