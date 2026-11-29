/* poof demo mode: fake search + streamed answers so the ui can be judged without a backend.
   loaded only when the page is opened from a file or with ?demo in the url. */
(function () {
  const { MODES, route } = window.poofLib;
  // ?fast skips the fake delays (for screenshots and quick checks)
  const FAST = new URLSearchParams(location.search).has("fast");
  const sleep = ms => FAST ? Promise.resolve() : new Promise(r => setTimeout(r, ms));
  const DEMO_MODEL = { quick: "llama-3.1-8b", code: "qwen-2.5-coder-32b", deep: "llama-3.3-70b", news: "gemini-flash-lite",
                       read: "gemini-flash-lite", forum: "llama-3.1-8b", papers: "gemini-flash", learn: "gemma-4-26b", raw: "llama-3.1-8b" };
  const STATUS = { news: "searching news from the past week", read: "fetching the page", forum: "searching reddit, hn and forums",
                   papers: "searching arxiv, semantic scholar, pubmed", learn: "researching the topic", code: "searching docs and q&a sites", deep: "searching and reading 8 pages" };

  const ANSWERS = [
    { match: /\b(go|golang|reverse)\b/i,
      sources: [
        { url: "https://go.dev/blog/strings", title: "Strings, bytes, runes and characters in Go" },
        { url: "https://go.dev/ref/spec#Conversions", title: "The Go Programming Language Specification" },
        { url: "https://github.com/rivo/uniseg", title: "rivo/uniseg" } ],
      text:
"Go strings are byte sequences, so reversing byte by byte breaks multi-byte characters like `é` or emoji [1]. Convert to a slice of **runes** first [2].\n\n" +
"```go\nfunc Reverse(s string) string {\n\tr := []rune(s)\n\tfor i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {\n\t\tr[i], r[j] = r[j], r[i]\n\t}\n\treturn string(r)\n}\n```\n\n" +
"### which approach\n\n" +
"| approach | handles unicode | allocations |\n|:---|:---:|---:|\n| bytes | no | 1 |\n| runes | mostly | 2 |\n| grapheme clusters | yes | more |\n\n" +
"Runes still split characters built from several code points:\n\n- flags like 🇮🇳 are two runes\n- accented letters can be a base letter plus a combining mark\n  - `é` may be `e` + `\\u0301`\n\n" +
"Checklist:\n\n- [x] runes for most text\n- [ ] graphemes for emoji-heavy input, with ~~manual parsing~~ *uniseg* [3]\n\n" +
"> If your input is ASCII only, the byte version is fine and faster." },
    { match: /memory|stack|heap/i,
      sources: [{ url: "https://en.wikipedia.org/wiki/Memory_management", title: "Memory management" }],
      text: "**In one line:** a running program keeps its data in a few areas, each managed differently [1].\n\n" +
"```mermaid\nflowchart TD\n  subgraph M[\"computer memory\"]\n    S[\"stack: local variables\"]\n    H[\"heap: allocated objects\"]\n    G[\"globals: static data\"]\n  end\n  S -->|grows down| H\n  H -->|grows up| S\n  G --- S\n```\n\n" +
"- the **stack** holds function calls and local variables\n- the **heap** holds anything created at runtime\n- **globals** live for the whole program" },
    { match: /tcp|learn|teach/i,
      sources: [{ url: "https://developer.mozilla.org/en-US/docs/Glossary/TCP", title: "TCP - MDN" }],
      text: "**In one line:** TCP is a polite phone call between two computers: both agree to talk, every piece is numbered, and anything lost is sent again [1].\n\n" +
"## how it works\n\n1. **handshake**: the client says *SYN*, the server answers *SYN-ACK*, the client confirms with *ACK*.\n2. **numbered pieces**: data is split into segments, each with a sequence number.\n3. **acknowledgements**: the receiver confirms what arrived; missing pieces are resent.\n\n" +
"```mermaid\nsequenceDiagram\n  participant C as client\n  participant S as server\n  C->>S: SYN\n  S->>C: SYN-ACK\n  C->>S: ACK\n  C->>S: data, numbered\n  S->>C: ACK for each piece\n```\n\n" +
"## analogy\n\nLike posting a book one numbered page at a time and asking the reader to text back which pages arrived.\n\n" +
"## check yourself\n\n- What are the three steps of the handshake? *SYN, SYN-ACK, ACK.*\n- What happens to a lost segment? *It is sent again.*" },
    { match: /caffeine/i,
      sources: [
        { url: "https://www.ncbi.nlm.nih.gov/books/NBK223808/", title: "Pharmacology of Caffeine" },
        { url: "https://www.sleepfoundation.org/nutrition/caffeine-and-sleep", title: "Caffeine and Sleep" },
        { url: "https://www.fda.gov/consumers/consumer-updates/spilling-beans-how-much-caffeine-too-much", title: "How much caffeine is too much?" } ],
      text: "Caffeine's half-life in healthy adults is about **5 hours** [1], with a normal range of roughly 1.5–9.5 hours depending on genetics, liver function and smoking [2].\n\n- smokers clear it faster, often ~3 h\n- pregnancy can stretch it to 15 h or more\n- oral contraceptives roughly double it\n\nThe FDA puts the safe daily limit for most adults at `400 mg`, about four cups of coffee [3]." },
    { match: /.*/,
      sources: [
        { url: "https://docs.searxng.org/", title: "SearXNG docs" },
        { url: "https://developers.cloudflare.com/workers-ai/", title: "Workers AI" } ],
      text: "This is demo mode, so no real search ran. Once the backend is wired up, poof will search the web through a private SearXNG instance [1], read the top few pages, and stream a short cited answer from a fast model [2].\n\nTry asking *how to reverse a string in go* to see code blocks and tables, or tap *follow up* under an answer to ask about it." },
  ];

  window.poofDemoStream = async function* (q, signal, chosen, context) {
    const pick = ANSWERS.find(d => d.match.test(context ? context.q + " " + q : q));
    const mode = chosen === "auto" ? route(q) : chosen;
    yield { type: "mode", mode, auto: chosen === "auto" };
    if (/rate ?limit test/i.test(q)) { await sleep(200); yield { type: "_http", status: 429, retryAfter: 12 }; return; }
    if (mode !== "raw") {
      await sleep(250); if (signal.aborted) return;
      yield { type: "status", text: STATUS[mode] || "searching the web" };
      await sleep(300); if (signal.aborted) return;
      yield { type: "status", text: mode === "read" ? "reading 1 page" : "reading 3 pages" };
      await sleep(300); if (signal.aborted) return;
      yield { type: "sources", sources: pick.sources };
    } else {
      yield { type: "status", text: "thinking" };
      await sleep(250); if (signal.aborted) return;
    }
    yield { type: "model", model: DEMO_MODEL[mode], provider: "cloudflare workers ai (demo)" };
    const text = (context ? "Following up on your last question.\n\n" : "") + pick.text;
    for (const w of text.match(/\S+\s*|\s+/g)) {
      if (signal.aborted) return;
      yield { type: "token", text: w };
      await sleep(14 + Math.random() * 26);
    }
    yield { type: "done", model: DEMO_MODEL[mode] + " (demo)" };
  };
  window.poofDemoFund = { raised: 0, goal: 40 };   // same as the real server until donations start
})();
