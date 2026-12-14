// Fakes shared by the tests: what the workflow does outside orc.
exports.edge = [
  fake.type("github.comment", { port: "done" }),
  fake.job("shell", (job) => ({ port: job.params.cmd.includes("lint") ? "pass" : "fail" })),
];
