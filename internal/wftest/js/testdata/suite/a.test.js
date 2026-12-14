const { value } = require("../mods/sub/b.js");
describe("group", () => {
  test("passes", () => { expect(value).toBe(42); });
  test("fails", () => { expect(1).toBe(2); });
  test("throws", () => { throw new Error("boom"); });
  test("after", () => { expect([1, { a: 1 }]).toEqual([1, { a: 1 }]); });
});
