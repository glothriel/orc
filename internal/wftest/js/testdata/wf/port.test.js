test("unknown port", () => { runWorkflow("solo", { fakes: [fake.node("deploy", { port: "nope" })] }); });
