import { expect, test } from "bun:test";
import { redactSecrets } from "../src/modules/brain/shared";

test("redactSecrets keeps git commit hashes but hides keys", () => {
  const sha = "0b6a6a3d4c5e6f708192a3b4c5d6e7f801234567";
  expect(redactSecrets(`fixed in ${sha}`)).toBe(`fixed in ${sha}`);
  expect(redactSecrets("key " + "a".repeat(32))).toBe("key ••••");
  expect(redactSecrets("hash " + "b".repeat(64))).toBe("hash ••••");
  expect(redactSecrets("token=abcd1234efgh")).toBe("token=••••");
  expect(redactSecrets("Authorization: Bearer abcdefgh12345678")).toBe("Authorization: Bearer ••••");
});
