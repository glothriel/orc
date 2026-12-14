const { build } = require("./helpers.js");
describe("notify", () => {
  test("comments after the build", () => {
    const r = runWorkflow("notify", {
      input: { issue: "o/r#1" },
      fakes: [build, fake.node("report", { port: "done" })],
    });
    expect(r.status).toBe("success");
    expect(r.path()).toEqual(["build", "report", "done"]);
  });
});
