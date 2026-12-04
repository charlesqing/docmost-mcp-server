import assert from "node:assert/strict";
import test from "node:test";
import { DocmostClient } from "./client.js";
import { applyEdits, type PageEdit } from "./util.js";

const UUID = "0192f1a2-3b4c-7d5e-8f60-123456789abc";

function stubClient(page: unknown): { client: DocmostClient; calls: unknown[] } {
  const client = new DocmostClient({
    baseUrl: "http://docmost.test",
    authToken: "token",
    sessionPath: "unused",
    readOnly: false,
  });
  const calls: unknown[] = [];
  client.request = (async (path: string, body?: unknown) => {
    calls.push({ path, body });
    return page;
  }) as DocmostClient["request"];
  return { client, calls };
}

test("uploadFile refuses relative paths before any upload request", async () => {
  const { client, calls } = stubClient(undefined);
  await assert.rejects(
    () => client.uploadFile(UUID, "relative.txt"),
    /must be an absolute path/,
  );
  assert.equal(calls.length, 0);
});

test("resolvePageId passes UUIDs through without a lookup", async () => {
  const { client, calls } = stubClient(undefined);
  assert.equal(await client.resolvePageId(UUID), UUID);
  assert.equal(calls.length, 0);
});

test("resolvePageId resolves a slugId via /pages/info", async () => {
  const { client, calls } = stubClient({ id: UUID, slugId: "aB3dE5fG7h" });
  assert.equal(await client.resolvePageId("aB3dE5fG7h"), UUID);
  assert.deepEqual(calls, [{ path: "/pages/info", body: { pageId: "aB3dE5fG7h" } }]);
});

test("resolvePageId reports a missing page by the value given", async () => {
  const { client } = stubClient(undefined);
  await assert.rejects(client.resolvePageId("missing"), /Page not found: missing/);
});

const SLUG = "aB3dE5fG7h";
const para = (id: string, text: string) => ({
  type: "paragraph",
  attrs: { id },
  content: [{ type: "text", text }],
});
const pageDoc = () => ({
  type: "doc",
  content: [
    { type: "heading", attrs: { id: "h1", level: 2 }, content: [{ type: "text", text: "Intro" }] },
    para("p1", "Hello world."),
    { type: "heading", attrs: { id: "h2", level: 2 }, content: [{ type: "text", text: "Next" }] },
    para("p2", "Keep me."),
  ],
});

function editClient(readOnly = false): { client: DocmostClient; writes: { path: string; body: any }[] } {
  const client = new DocmostClient({
    baseUrl: "http://docmost.test",
    authToken: "token",
    sessionPath: "unused",
    readOnly,
  });
  const writes: { path: string; body: any }[] = [];
  (client as unknown as { writeChecked: boolean }).writeChecked = true; // skip the version probe
  client.request = (async (path: string, body?: any) => {
    if (path === "/pages/info") {
      return { id: UUID, slugId: SLUG, title: "T", updatedAt: "2026-11-21T12:00:00.000Z", content: pageDoc() };
    }
    writes.push({ path, body });
    return { id: UUID, slugId: SLUG, title: "T", updatedAt: "2026-11-21T12:05:00.000Z" };
  }) as DocmostClient["request"];
  return { client, writes };
}

test("editPage reads by slugId and writes one JSON replace with untouched blocks as read", async () => {
  const { client, writes } = editClient();
  const result = await client.editPage(SLUG, [
    { mode: "replace_text", old_text: "Hello world.", new_text: "Hi." },
    { mode: "insert_after_section", heading: "Intro", markdown: "added" },
  ]);
  assert.equal(writes.length, 1);
  assert.equal(writes[0]?.path, "/pages/update");
  assert.equal(writes[0]?.body.pageId, UUID);
  assert.equal(writes[0]?.body.format, "json");
  assert.equal(writes[0]?.body.operation, "replace");
  const sent = writes[0]?.body.content.content;
  assert.deepEqual(sent[1], para("p1", "Hi."));
  assert.deepEqual(sent[3], pageDoc().content[2]);
  assert.deepEqual(sent.at(-1), pageDoc().content[3]);
  assert.equal(result.updatedAt, "2026-11-21T12:05:00.000Z");
});

test("editPage writes nothing when any edit fails and names the edit", async () => {
  const { client, writes } = editClient();
  await assert.rejects(
    client.editPage(UUID, [
      { mode: "replace_text", old_text: "Hello world.", new_text: "Hi." },
      { mode: "delete_section", heading: "Missing" },
    ]),
    /Edit #2 \(delete_section\) failed, nothing was written.*not found/,
  );
  assert.equal(writes.length, 0);
});

test("editPage refuses a stale expected_updated_at and accepts a matching one", async () => {
  const { client, writes } = editClient();
  const edit = [{ mode: "replace_text" as const, old_text: "Keep me.", new_text: "Kept." }];
  await assert.rejects(client.editPage(UUID, edit, "2026-11-21T11:59:59.000Z"), /Page changed since/);
  assert.equal(writes.length, 0);
  await client.editPage(UUID, edit, "2026-11-21T12:00:00Z");
  assert.equal(writes.length, 1);
});

test("editPage refuses to run when DOCMOST_READ_ONLY is set", async () => {
  const { client, writes } = editClient(true);
  await assert.rejects(
    client.editPage(UUID, [{ mode: "delete_section", heading: "Intro" }]),
    /DOCMOST_READ_ONLY/,
  );
  assert.equal(writes.length, 0);
});

test("applyEdits reports what each edit changed and requires its fields", () => {
  assert.throws(
    () => editClientApply({ mode: "replace_section", heading: "Intro" }),
    /Edit #1 \(replace_section\).*markdown is required/,
  );
});

function editClientApply(edit: PageEdit) {
  return applyEdits(pageDoc(), [edit]);
}

test("assertPageEditable refuses locked pages", () => {
  const { client } = stubClient(undefined);
  assert.throws(
    () => client.assertPageEditable({ id: UUID, isLocked: true }, "slug"),
    /is locked in Docmost/,
  );
});

test("assertPageEditable refuses base pages", () => {
  const { client } = stubClient(undefined);
  assert.throws(
    () => client.assertPageEditable({ id: UUID, isBase: true }, "slug"),
    /is a Docmost base/,
  );
});

test("assertPageEditable accepts ordinary pages", () => {
  const { client } = stubClient(undefined);
  assert.doesNotThrow(() => client.assertPageEditable({ id: UUID }, "slug"));
  assert.doesNotThrow(() => client.assertPageEditable({ id: UUID, isLocked: false, isBase: false }, "slug"));
});

test("resolveSpaceId paginates past the first 100 spaces", async () => {
  const client = new DocmostClient({
    baseUrl: "http://docmost.test",
    authToken: "token",
    sessionPath: "unused",
    readOnly: false,
  });
  const pageOf = (i: number) => ({ id: `id-${i}`, slug: `space-${i}` });
  const pages = [
    { items: Array.from({ length: 100 }, (_, i) => pageOf(i)), meta: { nextCursor: "c1" } },
    { items: [pageOf(100), pageOf(101)], meta: {} },
  ];
  const calls: unknown[] = [];
  client.request = (async (path: string, body?: any) => {
    calls.push(body);
    return pages.shift() ?? { items: [] };
  }) as DocmostClient["request"];
  assert.equal(await client.resolveSpaceId("space-101"), "id-101");
  assert.equal(calls.length, 2);
  assert.deepEqual(calls[0], { limit: 100, cursor: undefined });
  assert.deepEqual(calls[1], { limit: 100, cursor: "c1" });
  // Cached: resolving again makes no request.
  assert.equal(await client.resolveSpaceId("space-101"), "id-101");
  assert.equal(calls.length, 2);
});

test("resolvePageId caches slug resolutions", async () => {
  const { client, calls } = stubClient({ id: UUID, slugId: SLUG });
  assert.equal(await client.resolvePageId(SLUG), UUID);
  assert.equal(await client.resolvePageId(SLUG), UUID);
  assert.equal(calls.length, 1);
});

test("markdownLosses probes once per page revision", async () => {
  const { client } = stubClient(undefined);
  let probes = 0;
  const probe = async () => {
    probes += 1;
    return { content: { type: "doc", content: [] } };
  };
  const first = await client.markdownLosses(UUID, "rev-1", probe);
  const second = await client.markdownLosses(UUID, "rev-1", probe);
  assert.deepEqual(first, second);
  assert.equal(probes, 1);
  await client.markdownLosses(UUID, "rev-2", probe);
  assert.equal(probes, 2);
});

test("an invalid DOCMOST_API_TIMEOUT_MS fails fast", () => {
  const previous = process.env.DOCMOST_API_TIMEOUT_MS;
  process.env.DOCMOST_API_TIMEOUT_MS = "nope";
  try {
    assert.throws(
      () =>
        new DocmostClient({
          baseUrl: "http://docmost.test",
          authToken: "token",
          sessionPath: "unused",
          readOnly: false,
        }),
      /Invalid DOCMOST_API_TIMEOUT_MS/,
    );
  } finally {
    if (previous === undefined) delete process.env.DOCMOST_API_TIMEOUT_MS;
    else process.env.DOCMOST_API_TIMEOUT_MS = previous;
  }
});
