import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { createSha256, sha256Hex } from "./static/sha256.js";

function nodeHex(input) {
  return createHash("sha256").update(input).digest("hex");
}

const vectors = [
  "",
  "abc",
  "a".repeat(1000),
  "The quick brown fox jumps over the lazy dog",
  "\u0000\u0001binary\u00ff",
];
for (const text of vectors) {
  const bytes = new TextEncoder().encode(text);
  assert.equal(sha256Hex(bytes), nodeHex(bytes), `vector ${JSON.stringify(text.slice(0, 20))}`);
}

const binary = Uint8Array.from({ length: 256 }, (_, i) => i);
assert.equal(sha256Hex(binary), nodeHex(binary), "binary 0..255");

for (const chunkSize of [1, 3, 7, 64, 65, 137]) {
  const input = new TextEncoder().encode("streaming sha256 test ".repeat(300));
  const h = createSha256();
  for (let i = 0; i < input.length; i += chunkSize) {
    h.update(input.subarray(i, Math.min(input.length, i + chunkSize)));
  }
  const first = h.hex();
  const second = h.hex();
  assert.equal(first, nodeHex(input), `chunked ${chunkSize}`);
  assert.equal(second, first, "hex must be repeatable/non-mutating");
}

console.log("sha256 vectors ok");
