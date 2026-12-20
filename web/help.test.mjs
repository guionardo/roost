import assert from "node:assert/strict";
import fs from "node:fs";

const source = fs.readFileSync(new URL("./static/help.js", import.meta.url), "utf8");
const moduleUrl = "data:text/javascript;base64," + Buffer.from(source).toString("base64");
const { helpSections } = await import(moduleUrl);

assert.ok(Array.isArray(helpSections) && helpSections.length >= 6, "help sections missing");
const slugs = helpSections.map((section) => section.slug);
assert.equal(new Set(slugs).size, slugs.length, "help slugs must be unique");
for (const expected of ["quick", "agents", "terminal", "files", "smart", "server-url", "windows", "auth"]) {
  assert.ok(slugs.includes(expected), "missing help topic " + expected);
}
for (const section of helpSections) {
  assert.ok(section.title && section.summary, "section title/summary required: " + section.slug);
  assert.ok(Array.isArray(section.blocks) && section.blocks.length > 0, "blocks required: " + section.slug);
  for (const block of section.blocks) {
    if (block.type === "table") {
      assert.ok(Array.isArray(block.headers) && Array.isArray(block.rows), "bad table in " + section.slug);
      for (const row of block.rows) assert.equal(row.length, block.headers.length, "table row width mismatch in " + section.slug);
    }
    if (block.type === "list" || block.type === "steps") {
      assert.ok(Array.isArray(block.items) && block.items.length > 0, "bad list in " + section.slug);
    }
  }
}
const allText = source;
for (const expected of [
  "roost-agent -status",
  "/agent/probe",
  "transfer-roots.json",
  "server-url.json",
  "SeBatchLogonRight",
  "X-Roost-SHA256",
  "smartctl",
  "maintenance mode",
  "-CreateUser",
]) {
  assert.ok(allText.includes(expected), "help content missing " + expected);
}
console.log("help content ok");
