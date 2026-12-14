test("step limit", () => { runWorkflow("flow", { input: { target: "x" }, maxSteps: 2, fakes: [fake.type("deploy", { port: "ok" }), fake.job("shell", { port: "fail" })] }); });
