// run: node --test web/tests/*.test.js
const test = require("node:test");
const assert = require("node:assert/strict");
const lib = require("../assets/lib.js");

test("route picks a mode from the question", () => {
  const cases = {
    "how to reverse a string in go": "code",
    "TypeError: undefined is not a function": "code",
    "https://go.dev/blog/strings what is this about": "read",
    "latest news on nasa": "news",
    "is the steam deck worth it": "forum",
    "any studies on intermittent fasting": "papers",
    "rewrite this email politely": "raw",
    "write a haiku about rain": "raw",
    "what's 15% of 240": "raw",
    "12 * 7": "raw",
    "compare postgres vs mysql": "deep",
    "half-life of caffeine": "quick",
    "teach me how tcp works": "deep",   // learn is opt-in only
    "TypeError: Cannot read properties of undefined (reading 'map') react": "code",
    "ValueError in pandas merge": "code",
  };
  for (const [q, mode] of Object.entries(cases)) assert.equal(lib.route(q), mode, q);
});

test("every mode id is unique and auto comes first", () => {
  const ids = lib.MODES.map(m => m.id);
  assert.equal(ids[0], "auto");
  assert.equal(new Set(ids).size, ids.length);
});

test("esc neutralises html", () => {
  assert.equal(lib.esc(`<a href="x">'&'</a>`), "&lt;a href=&quot;x&quot;&gt;&#39;&amp;&#39;&lt;/a&gt;");
});

test("safeUrl only allows http(s)", () => {
  assert.equal(lib.safeUrl("https://a.b/c"), "https://a.b/c");
  assert.equal(lib.safeUrl("javascript:alert(1)"), "#");
  assert.equal(lib.safeUrl("data:text/html,x"), "#");
});

test("host strips www and survives junk", () => {
  assert.equal(lib.host("https://www.example.com/x"), "example.com");
  assert.equal(lib.host("not a url"), "not a url");
});

test("tokRate: exact with usage, estimated without, empty when too short", () => {
  assert.equal(lib.tokRate("x".repeat(400), 200, 0, 1000), "200 tok/s");
  assert.equal(lib.tokRate("x".repeat(400), 0, 0, 1000), "~100 tok/s");
  assert.equal(lib.tokRate("hi", 0, 0, 100), "");
  assert.equal(lib.tokRate("", 50, 0, 1000), "");
});

test("retryAfter handles seconds, dates and garbage", () => {
  assert.equal(lib.retryAfter("42"), 42);
  assert.equal(lib.retryAfter("0"), 1);
  assert.equal(lib.retryAfter(null), 60);
  assert.equal(lib.retryAfter("soon"), 60);
  const now = Date.parse("2026-11-26T12:00:00Z");
  assert.equal(lib.retryAfter("Thu, 26 Nov 2026 12:00:30 GMT", now), 30);
});

test("asciiBar draws wget-style bars", () => {
  assert.deepEqual([lib.asciiBar(0, 10).fill, lib.asciiBar(0, 10).empty], [">", 9]);
  assert.deepEqual([lib.asciiBar(70, 10).fill, lib.asciiBar(70, 10).empty], ["======>", 3]);
  assert.deepEqual([lib.asciiBar(100, 10).fill, lib.asciiBar(100, 10).empty], ["==========", 0]);
  assert.equal(lib.asciiBar(150, 10).fill, "==========");
  const g = lib.asciiBar(70, 10, 2);
  assert.equal(g.fill, "==≡===>");
  assert.equal(g.glintAt, 2);
  assert.equal(lib.asciiBar(70, 10, 6).glintAt, -1, "glint pauses past the body");
});

test("parseFollowup reads the + prefix", () => {
  assert.deepEqual(lib.parseFollowup("+ what about rust"), { followup: true, q: "what about rust" });
  assert.deepEqual(lib.parseFollowup("+what about rust"), { followup: true, q: "what about rust" });
  assert.deepEqual(lib.parseFollowup("c++ vs rust"), { followup: false, q: "c++ vs rust" });
  assert.deepEqual(lib.parseFollowup("  plain  "), { followup: false, q: "plain" });
});

test("threadOf walks a follow-up chain, oldest first, keeping the root", () => {
  const t1 = { _q: "latest go release", _md: "go 1.27.4" };
  const t2 = { _q: "what changed", _md: "iterators", _ctx: t1 };
  const t3 = { _q: "and in 1.26", _md: "json v2", _ctx: t2 };
  const t4 = { _q: "how to upgrade", _md: "go install", _ctx: t3 };
  const t5 = { _q: "on windows", _md: "msi", _ctx: t4 };
  const t6 = { _q: "is it safe", _md: "yes", _ctx: t5 };
  assert.deepEqual(lib.threadOf(null), []);
  assert.deepEqual(lib.threadOf(t1), []);
  assert.deepEqual(lib.threadOf(t3).map(x => x.q), ["latest go release", "what changed"]);
  // prev is t6: earlier turns t1..t5, capped at 4 with the root kept
  assert.deepEqual(lib.threadOf(t6).map(x => x.q), ["latest go release", "and in 1.26", "how to upgrade", "on windows"]);
  assert.equal(lib.threadOf(t2, 4, 3)[0].a, "go ");
  const loop = { _q: "a", _md: "b" }; loop._ctx = loop;
  assert.deepEqual(lib.threadOf({ _q: "c", _md: "d", _ctx: loop }).length, 1);
});
