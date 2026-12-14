exports.edge = [
  fake.type("deploy", { port: "ok", output: { url: "u" } }),
  fake.job("shell", (job) => ({ port: job.params.cmd.indexOf("lint") >= 0 ? "pass" : "fail" })),
];
