import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

import { decodeRepositoryEvent, type RepositoryEvent } from "../src/index.ts";

// Events encoded by Gelato's Go encoder, in hexadecimal. The Go test
// TestRepositoryEventsFixtureMatchesEncoder in pkg/messages keeps them current.
const encoded: Record<string, string> = JSON.parse(
  readFileSync(
    new URL("../testdata/repository-events.json", import.meta.url),
    "utf8",
  ),
);

// Typed as RepositoryEvent, so that a declared field type which differs from
// the decoded value fails to compile.
const events: Record<string, RepositoryEvent> = {
  allFields: {
    id: "8c5f3f0e-6a4e-4c56-9d53-0f6f6a1f7b11",
    type: "repository.remote.pushed",
    repository: "platform/api",
    projectName: "Platform API",
    remote: "origin",
    mirror: true,
    oldName: "platform/old-api",
    newName: "platform/api",
    ref: "refs/heads/main",
    branch: "main",
    tag: "v1.0.0",
    oldSha: "0000000000000000000000000000000000000000",
    newSha: "4b825dc642cb6eb9a060e54bf8d69288fbee4904",
    actor: "ada",
    // Go encodes nanoseconds, and a Date keeps milliseconds.
    timestamp: new Date("2026-12-01T12:34:56.789Z"),
  },
  requiredFields: {
    id: "2f1c1d1a-3b52-4b0e-8a35-5f0f3f0c9a22",
    type: "repository.added",
    repository: "docs",
    timestamp: new Date("2026-12-01T00:00:00.000Z"),
  },
};

test("the fixture and the expected events have the same names", () => {
  assert.deepEqual(Object.keys(encoded).sort(), Object.keys(events).sort());
});

for (const [name, want] of Object.entries(events)) {
  test(`decodes a Go-encoded event with ${name}`, () => {
    const event = decodeRepositoryEvent(Buffer.from(encoded[name]!, "hex"));

    assert.ok(event.timestamp instanceof Date);
    assert.equal(event.timestamp.getTime(), want.timestamp.getTime());
    assert.deepEqual(event, want);
  });
}
