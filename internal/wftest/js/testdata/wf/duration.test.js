const start = () => runWorkflow("slow", { input: { target: "lint" }, fakes: [require("./fakes.js").edge] });
test("14d fires", (t) => {
  const r = start();
  t.clock.advance("13d");
  expect(r.stalled.node).toBe("wait");
  t.clock.advance("1d");
  expect(r.status).toBe("failed");
  expect(r.path()).toEqual(["lint", "deploy", "wait", "late"]);
});
test("compound and ms", (t) => {
  const r = start();
  t.clock.advance("1h30m");
  t.clock.advance(1000);
  expect(r.stalled.node).toBe("wait");
});
test("zero", (t) => {
  const r = start();
  t.clock.advance("0");
  t.clock.advance(0);
  expect(r.stalled.node).toBe("wait");
});
test("negative string", (t) => { start(); t.clock.advance("-1h"); });
test("negative number", (t) => { start(); t.clock.advance(-5); });
test("week", (t) => { start(); t.clock.advance("1w"); });
test("garbage", (t) => { start(); t.clock.advance("x"); });
