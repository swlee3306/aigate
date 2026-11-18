import { greeting } from "./greeting";

test("greeting", () => {
  expect(greeting()).toBe("hello");
});
