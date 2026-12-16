const inputs = { repo: "o/r", branch: "b", issue: "o/r#1" };

// The inner agent of `qa` runs in a real child workflow run; only its job is
// faked. The child ends while the review still runs, and the wait finds the
// event that came before it subscribed.
const agents = [
  fake.job("develop", { port: "done" }),
  fake.job("review", { port: "approved" }),
  fake.job("fix", { port: "done" }),
];

describe("async-qa", () => {
  test("the result of qa is taken after the review", () => {
    const r = runWorkflow("async-qa", { input: inputs, fakes: [agents, fake.job("qa", { port: "passed", output: { verdict: "passed" } })] });
    expect(r.status).toBe("success");
    expect(r.path()).toEqual(["develop", "qa", "review", "wait-qa", "judge", "done"]);
    expect(r.children.length).toBe(1);
    expect(r.vars.qa_status).toBe("success");
    expect(r.vars.qa.session_id).toBeTruthy();
  });

  test("a failed qa is continued by a later agent", () => {
    // every child is a new workflow run, so its node run number is always 1
    let runs = 0;
    const qa = fake.job("qa", () => (++runs === 1 ? { status: "failed", error: "boom", output: { session_id: "qa-session" } } : { port: "passed", output: { verdict: "passed" } }));
    const r = runWorkflow("async-qa", {
      input: inputs,
      fakes: [agents, qa],
    });
    expect(r.status).toBe("success");
    expect(r.path()).toEqual(["develop", "qa", "review", "wait-qa", "judge", "fix", "qa", "review", "wait-qa", "judge", "done"]);
    expect(r.children.length).toBe(2);
    expect(r.calls("fix")[0].params.session_id).toBe("qa-session");
  });

  test("problems found by qa are fixed", () => {
    let runs = 0;
    const qa = fake.job("qa", () => (++runs === 1 ? { port: "broken", output: { verdict: "broken" } } : { port: "passed", output: { verdict: "passed" } }));
    const r = runWorkflow("async-qa", { input: inputs, fakes: [agents, qa] });
    expect(r.status).toBe("success");
    expect(r.calls("fix").length).toBe(1);
    expect(r.calls("fix")[0].params.session_id).toBeTruthy();
  });

  test("a qa that crashed without a session ends the workflow run as failed", () => {
    const qa = fake.job("qa", { status: "failed", error: "crash" });
    const r = runWorkflow("async-qa", { input: inputs, fakes: [agents, qa] });
    expect(r.status).toBe("failed");
    expect(r.calls("fix").length).toBe(0);
  });
});
