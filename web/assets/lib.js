/* poof: pure helpers with no DOM access. loaded in the browser as globals, and by node tests via require(). */
(function (root) {
  const esc = s => String(s).replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const safeUrl = u => /^https?:\/\//i.test(String(u)) ? String(u) : "#";
  const host = u => { try { return new URL(u).hostname.replace(/^www\./, ""); } catch { return String(u); } };

  // answer modes for demo mode only: a real server sends its own list (the modes in poof.yaml) from /api/config.
  const MODES = [
    { id: "auto",   desc: "picks a mode from your question" },
    { id: "quick",  desc: "facts and quick lookups, short answers" },
    { id: "code",   desc: "programming, errors, apis, docs" },
    { id: "deep",   desc: "comparisons and explanations, more pages" },
    { id: "news",   desc: "recent events, newest first, many outlets" },
    { id: "read",   desc: "paste a url, ask about that page" },
    { id: "forum",  desc: "real opinions from reddit, hn, forums" },
    { id: "papers", desc: "studies and research, cites year" },
    { id: "learn",  desc: "teaches step by step, with diagrams (only when chosen)" },
    { id: "books",  desc: "find books, authors, editions (only when chosen)" },
    { id: "raw",    desc: "no web search, model only, fastest" },
  ];

  // auto routing for demo mode only. the server routes with its classifier, and with poof.yaml's rules as fallback.
  // questions about poof itself never search (see internal/modes: AboutPoof)
  const ABOUT_POOF = /^\s*(who|what)\s+(are|r)\s+(you|u)\b|^\s*who\s+(made|built|created|runs|owns|developed|programmed)\s+(you|u|this|poof)\b|\b(your|poof'?s)\s+(creator|developer|maker|owner)\b|\b(what|who)(\s+is|'s)\s+poof\b|\babout\s+poof\b|\b(support|fund|donate|donating|sponsor|help|use|trust)\s+(to\s+)?poof\b|\bpoof\b.*\b(work|free|fund|donat|support|sponsor|privacy|private|save|store|log|ads?|money|made|built|run|cost)|\bare\s+you\s+(an?\s+)?(ai|bot|human|chatgpt|gpt|llm)\b|^\s*(can|could|do|does|will)\s+(you|u|poof)\s+(read|see|open|use|search|browse|remember|understand|handle|process|accept|do|speak|translate|write|code|summari[sz]e)\b|^\s*(hi|hey|hello|hiya|yo|sup|thanks|thank you|thx|ty|ok|okay|cool|nice|great|lol|bye|good (morning|afternoon|evening|night))\b[\w\s,!?.'’]{0,40}$|\bhow\s+(are|r)\s+(you|u)\b|\bwhat'?s\s+up\b|\bhow'?s\s+it\s+going\b/i;

  function route(q) {
    if (ABOUT_POOF.test(q)) return "raw";
    const s = String(q).toLowerCase();
    if (/https?:\/\/\S+/.test(q)) return "read";
    if (/\b(install(ing)?|set ?up|setting up|upgrade|upgrading|uninstall|download|configure)\b[^?]{0,40}\b(golang|go|rust|python|node(\.?js)?|deno|bun|java|jdk|kotlin|swift|typescript|php|ruby|react|vue|django|kubernetes|k8s|docker|postgres(ql)?|git|npm|pip|cargo)\b/.test(s)) return "code";
    if (/\b(go|golang|rust|python|node(\.?js)?|deno|bun|java|jdk|kotlin|swift|typescript|php|ruby|elixir|zig|dart|flutter|react|vue|svelte|angular|next\.?js|nuxt|django|flask|fastapi|rails|laravel|spring|kubernetes|k8s|docker|postgres(ql)?|mysql|sqlite|redis|nginx|git|npm|pnpm|pip|cargo|llvm|gcc|clang|linux kernel|ubuntu|debian|fedora|tailwind|vite|webpack)\b[^?]{0,30}\b(releases?|versions?|updates?|changelog|release notes)\b|\b(releases?|versions?|changelog|release notes)\s+(of\s+)?(go|golang|rust|python|node(\.?js)?|java|kotlin|swift|typescript|react|vue|django|kubernetes|docker|postgres(ql)?)\b/.test(s)) return "code";
    if (/```|`[^`]+`|=>|::|\b\w*(error|exception)\b|\b(in go|golang|python|javascript|typescript|rust|java|kotlin|swift|c\+\+|c#|sql|regex|bash|docker|npm|pip|cargo|react|vue|svelte|node|deno|django|flask|rails|kubernetes|git|traceback|segfault|stack ?trace|compile|function|api|bug)\b/.test(s)) return "code";
    if (/\b(today|yesterday|latest|breaking|news|this week|right now|currently|20\d\d)\b/.test(s)) return "news";
    if (/\b(reddit|hacker news|worth it|opinions?|experiences? with|anyone (tried|used)|recommend(ation)?s?)\b/.test(s)) return "forum";
    if (/\b(study|studies|paper|papers|research|evidence|meta-analysis|peer[- ]reviewed|arxiv|clinical trials?)\b/.test(s)) return "papers";
    if (/^(please\s+)?(rewrite|reword|rephrase|translate|brainstorm|draft|calculate|solve|write|compose|summari[sz]e this|proofread|fix the grammar|make (this|it) (shorter|longer|formal|friendlier))\b|\b(haiku|poem|limerick|short story|a joke|riddle|tongue twister)\b/.test(s)
        || /^[\s\d.,%()+\-*/^x=?]+$|\b\d+(\.\d+)?\s*%\s*of\s*\d+|\b\d+(\.\d+)?\s*([-+*/x^]|times|plus|minus|divided by|to the power of)\s*\d+/.test(s)) return "raw";
    if (/\b(teach me|i want to learn|help me understand|learn about|eli5|explain like i'?m|from scratch|for beginners|crash course|tutorial (on|for)|walk me through|break (it|this) down|basics of|introduction to|intro to)\b/.test(s)) return "deep";   // learn is opt-in only
    if (/\b(compare|vs\.?|versus|explain|why|how does|pros and cons|difference between)\b/.test(s) || s.split(/\s+/).length > 18) return "deep";
    return "quick";
  }

  // tokens per second, from first to last streamed token. exact when the server reports usage, else ~4 chars per token.
  function tokRate(text, outTokens, firstMs, lastMs) {
    const span = (lastMs - firstMs) / 1000;
    if (!text || !(span > 0.2)) return "";
    const toks = outTokens || Math.round(text.length / 4);
    return `${outTokens ? "" : "~"}${Math.round(toks / span)} tok/s`;
  }

  // Retry-After is either seconds or an http date. returns whole seconds, minimum 1, default 60.
  function retryAfter(header, now = Date.now()) {
    if (!header) return 60;
    const n = Number(header);
    if (Number.isFinite(n)) return Math.max(1, Math.ceil(n));
    const t = Date.parse(header);
    return Number.isFinite(t) ? Math.max(1, Math.ceil((t - now) / 1000)) : 60;
  }

  // wget-style ascii bar: [======>---]. glint (or -1) marks one filled cell as ≡.
  function asciiBar(pct, cells, glint = -1) {
    const on = Math.round(Math.max(0, Math.min(100, pct)) / 100 * cells);
    const fill = [...(on >= cells ? "=".repeat(cells) : "=".repeat(Math.max(0, on - 1)) + ">")];
    const body = fill.length > 1 ? fill.length - (fill[fill.length - 1] === ">" ? 1 : 0) : 0;
    const at = glint >= 0 && body ? glint % (body + 3) : -1;   // +3 = a short pause between passes
    return { fill: fill.map((c, i) => (i === at ? "≡" : c)).join(""), glintAt: at < body ? at : -1, empty: cells - fill.length };
  }

  // "+ question" asks a follow-up that carries the previous answer as context
  function parseFollowup(q) {
    const m = /^\+\s*([\s\S]+)$/.exec(String(q).trim());
    return m ? { followup: true, q: m[1].trim() } : { followup: false, q: String(q).trim() };
  }

  // the earlier turns of a follow-up thread, oldest first, not counting prev itself. walks the _ctx links that
  // each turn keeps to the answer it followed, so a long chain of follow-ups still remembers what it is about.
  // the thread's first question is always kept; older answers are clipped harder, they matter less.
  function threadOf(prev, maxTurns = 4, answerChars = 1500) {
    const out = [], seen = new Set();
    for (let t = prev && prev._ctx; t && !seen.has(t); t = t._ctx) {
      seen.add(t);
      if (t._q && t._md) out.unshift({ q: String(t._q).slice(0, 500), a: String(t._md).slice(0, answerChars) });
    }
    return out.length > maxTurns ? [out[0], ...out.slice(-(maxTurns - 1))] : out;
  }

  const api = { esc, safeUrl, host, MODES, route, tokRate, retryAfter, asciiBar, parseFollowup, threadOf };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.poofLib = api;
})(typeof window !== "undefined" ? window : globalThis);
