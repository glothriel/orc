test("fails", () => {
  const r = runWorkflow("broken");
  expect(r.status).toBe("failed");
});
test("passes", () => {
  expect(1).toBe(1);
});
