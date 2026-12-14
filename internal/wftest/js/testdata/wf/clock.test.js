test("clock", (t) => {
  const r = runWorkflow("flow", { input: { target: "lint" }, fakes: [require("./fakes.js").edge] });
  expect(r.stalled.node).toBe("wait");
  t.clock.advance("11m");
  expect(r.status).toBe("failed");
  expect(r.path()).toEqual(["lint", "deploy", "wait", "late"]);
  expect(r.stalled).toBe(null);
});
