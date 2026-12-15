describe("agents", () => {
  test("a faked agent job can be continued", () => {
    const r = runWorkflow("agents", { fakes: [fake.job("first", {}), fake.job("second", {})] });
    expect(r.status).toBe("success");
    expect(r.path()).toEqual(["first", "second", "done"]);
    expect(r.calls("second")[0].params.prompt_parts.node).toBe("second");
    expect(r.calls("second")[0].params.session_id).toBe("fake-session-first-1");
  });
  test("a session_id of the behavior wins", () => {
    const r = runWorkflow("agents", { fakes: [fake.job("first", { output: { session_id: "mine" } }), fake.job("second", {})] });
    expect(r.calls("second")[0].params.session_id).toBe("mine");
  });
  test("a faked node has no session to continue", () => {
    const r = runWorkflow("agents", { fakes: [fake.node("first", { port: "done" }), fake.job("second", {})] });
    expect(r.status).toBe("failed");
    expect(r.calls("second").length).toBe(0);
  });
});
