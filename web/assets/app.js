/* poof · app. needs lib.js first; marked + dompurify render answers; highlight.js loads only when an answer has code. */
(function () {
"use strict";
const { esc, safeUrl, host, MODES: DEMO_MODES, tokRate, retryAfter, asciiBar, parseFollowup, threadOf } = window.poofLib;

/* ---------- config ---------- */
// demo mode: opened from a file, or ?demo in the url. the real site talks to the go backend.
const DEMO = location.protocol === "file:" || new URLSearchParams(location.search).has("demo");
let TURNSTILE_SITEKEY = "";
// what this server runs, from /api/config (shown by /poof). demo mode fills in an example.
let serverInfo = DEMO ? {
  version: "demo", providers: ["cloudflare workers ai (demo)", "gonka (demo)"], router: "classifier + word rules (demo)", search: "none in demo mode",
  models: { "cloudflare workers ai (demo)": ["qwen3.8-27b", "gemma-4-26b-a4b-it", "glm-4.7-flash"], "gonka (demo)": ["GLM-5.3-Flash", "DeepSeek-V4-Flash-0731"] },
  leads: { quick: { model: "qwen3.8-27b", provider: "cloudflare workers ai" }, code: { model: "DeepSeek-V4-Flash-0731", provider: "gonka" },
           deep: { model: "GLM-5.3-Flash", provider: "gonka" } },
} : null;   // filled from /api/config at boot; empty = bot check off
// donate, sponsor and feature-request links come from the server (POOF_OC_SLUG, POOF_*_URL); demo shows examples
const links = () => (DEMO ? { donate: "https://opencollective.com/poof/donate", sponsor: "https://opencollective.com/poof/contact",
  issues: "https://github.com/example/poof/issues/new" } : serverInfo?.links) || {};
const linkOr = url => url ? link(url) : `<span style="color:var(--dim)">opening soon</span>`;
// running costs shown by /fund come from the server config (fund.costs in poof.yaml); demo shows an example
const DEMO_NEEDS = [
  { item: "vps",         what: "searxng + api server", cost: "~$6/mo",  by: null },
  { item: "llm credits", what: "model api usage",      cost: "~$25/mo", by: null },
  { item: "domain, cdn", what: "domain and cdn",       cost: "$0",      by: "covered" },
];
const needs = () => serverInfo?.costs || (DEMO ? DEMO_NEEDS : []);
// answer modes come from the server config (modes in poof.yaml); lib.js holds the demo list
let MODES = DEMO_MODES;
function useServerModes(info) {
  if (!Array.isArray(info?.modes) || !info.modes.length) return;
  MODES = [{ id: "auto", desc: "picks a mode from your question" },
           ...info.modes.map(m => ({ id: m.id, desc: m.desc + (m.auto ? "" : " (only when chosen)") }))];
}
const CONTEXT_CHARS = 4000;   // how much of the previous answer a "+" follow-up carries
const COLLAPSE_LINES = 30;    // code blocks longer than this start collapsed

/* ---------- dom helpers ---------- */
const $ = s => document.querySelector(s);
const root = document.documentElement, log = $("#log"), input = $("#q"), scroller = $("#scroll");
const el = (cls, html = "") => { const d = document.createElement("div"); d.className = cls; d.innerHTML = html; return d; };
const sleep = ms => new Promise(r => setTimeout(r, ms));
const cursorEl = () => { const c = document.createElement("span"); c.className = "cursor"; return c; };
const nearBottom = () => scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 80;
const toBottom = () => { scroller.scrollTop = scroller.scrollHeight; };
// screen readers hear the finished answer; the hidden text is cleared again so it never ends up in a copy
const announce = text => {
  const a = $("#announce"); a.textContent = "";
  setTimeout(() => (a.textContent = text), 50);
  setTimeout(() => (a.textContent = ""), 4000);
};
const reducedMotion = () => matchMedia("(prefers-reduced-motion: reduce)").matches;

/* ---------- ascii scramble: characters flicker through glyphs before settling ---------- */
const GLYPHS = "!<>-_\\/[]{}=+*^?#%&$@~|;:";
const glyph = () => GLYPHS[(Math.random() * GLYPHS.length) | 0];
// plans: [{ node, from, to, delay }] animated together in one frame loop; resolves when every character has settled
function scramble(plans, ms = 420) {
  if (reducedMotion()) { for (const p of plans) p.node.textContent = p.to; return Promise.resolve(); }
  const jobs = plans.map(p => {
    const len = Math.max(p.from.length, p.to.length);
    const d = p.delay || 0;
    return { node: p.node, chars: Array.from({ length: len }, (_, i) => ({
      from: p.from[i] ?? "", to: p.to[i] ?? "", start: d + Math.random() * ms * 0.35, end: d + ms * 0.35 + Math.random() * ms * 0.65 })) };
  });
  return new Promise(done => {
    const t0 = performance.now();
    const tick = now => {
      const t = now - t0;
      let left = 0;
      for (const j of jobs) {
        let out = "";
        for (const c of j.chars) {
          if (t >= c.end) out += c.to;
          else { left++; out += t < c.start ? c.from : (/\s/.test(c.from) && /\s/.test(c.to || " ") ? c.from : glyph()); }
        }
        j.node.textContent = out;
      }
      left ? requestAnimationFrame(tick) : done();
    };
    requestAnimationFrame(tick);
  });
}
const scrambleTo = (node, to, ms) => scramble([{ node, from: node.textContent, to }], ms);

// finished footers: wide and full layouts show "model · provider"; narrower ones swap between the two with a slow fade
const wideLayout = () => ["wide", "wider", "full"].includes(root.dataset.width);
function paintWho(el, i) {
  let names; try { names = JSON.parse(el.dataset.names); } catch { return; }
  if (wideLayout() || names.length < 2) {
    el.classList.remove("fading");
    el.textContent = names.join(" · ");
    el.style.minWidth = "";
    return;
  }
  el.style.minWidth = Math.max(...names.map(n => n.length)) + "ch";
  const next = names[i % names.length];
  if (el.textContent === next) return;
  if (reducedMotion()) { el.textContent = next; return; }
  el.classList.add("fading");
  setTimeout(() => { el.textContent = next; el.classList.remove("fading"); }, 450);
}
let whoTick = 0;
// footer names: "gemma-4-26b-a4b-it" → "gemma-4-26b", "cloudflare workers ai" → "cloudflare". full names stay in the tooltip.
const shortModel = m => String(m || "").replace(/^.*\//, "").replace(/:free$/, "")
  .replace(/-(instruct|it|chat|preview|fp8|fast|flash-preview)\b/gi, m => /flash/i.test(m) ? "-flash" : "")
  .replace(/-a\d+b\b/i, "").replace(/-\d{4}$/, "").replace(/-+$/, "").toLowerCase();
const shortProvider = p => ({ "cloudflare workers ai": "cloudflare", "openrouter": "openrouter", "zai": "z.ai", "gonka": "gonka", "kilo": "kilo", "google": "google", "groq": "groq" })[p] ?? String(p || "").split(" ")[0];
const paintAllWho = () => document.querySelectorAll(".meta .who[data-names]").forEach(el => paintWho(el, whoTick));
setInterval(() => { if (!document.hidden && !wideLayout()) { whoTick++; paintAllWho(); } }, 4000);

// /clear: every character on screen turns to noise, then the log empties
// /clear: the log fades and lifts away in one short move, then empties
async function wipeLog() {
  if (!reducedMotion() && log.childElementCount && log.animate) {
    await log.animate([{ opacity: 1, transform: "none" }, { opacity: 0, transform: "translateY(-8px)" }],
      { duration: 180, easing: "ease-in" }).finished.catch(() => {});
  }
  log.replaceChildren();
}
const loadScript = src => new Promise((res, rej) => {
  const s = document.createElement("script"); s.src = src; s.onload = res; s.onerror = rej; document.head.append(s);
});
// command output goes into the newest command block, so late async output (clipboard etc.) lands under its command
const sys = html => {
  const last = log.lastElementChild;
  (last && last.classList.contains("cmd") ? last : log).append(el("sys", html));
  toBottom();
};

/* ---------- prefs: theme, size, width, mode. no questions or answers are ever stored. ---------- */
const WIDTHS = ["narrow", "normal", "wide", "wider", "full"];
const SIZES = ["xs", "s", "m", "l", "xl"];
const THEMES = ["dark", "light", "auto"];
const COLORS = ["amber", "mint", "sky", "rose", "mono"];
const WEBS = ["auto", "on", "off"];   // /web: let poof decide, always search, never search
const currentWeb = () => WEBS.includes(prefs.web) ? prefs.web : "auto";
// what switching to each mode actually does, shown once on /mode <name>
const MODE_INFO = {
  auto:   "picks a mode from how you word each question.",
  quick:  "searches the web, reads 3 pages, answers in a few sentences. fastest with sources.",
  code:   "answers from the model; searches docs and q&a sites only when you mention an error, version or library.",
  deep:   "reads 6 pages and writes a longer answer with sections and tables. slower, uses more of the free budget.",
  news:   "searches news outlets and the past week of the web, one story per outlet, newest first, with dates.",
  read:   "fetches the url in your question and answers only about that page.",
  forum:  "searches reddit, hn and forums and sums up what people actually report.",
  papers: "searches arxiv, semantic scholar and pubmed and cites each study with its year.",
  learn:  "teaches any topic step by step: intuition, how it works, an example, an analogy, a diagram, and quick check questions.",
  books:  "searches open library for books, authors and editions, with free read or borrow links when there are any.",
  raw:    "no web search at all. the model answers from what it knows. fastest, may be out of date.",
};
const prefs = (() => { try { return JSON.parse(localStorage.getItem("poof:prefs")) || {}; } catch { return {}; } })();
for (const k of ["mono", "font", "model"]) delete prefs[k];   // retired settings
const savePrefs = () => { try { localStorage.setItem("poof:prefs", JSON.stringify(prefs)); } catch {} };
const currentMode = () => MODES.some(m => m.id === prefs.mode) ? prefs.mode : "auto";
function applyPrefs(p = prefs) {
  if (p.theme === "dark" || p.theme === "light") root.dataset.theme = p.theme; else delete root.dataset.theme;
  root.dataset.size = SIZES.includes(p.size) ? p.size : "m";
  root.dataset.width = WIDTHS.includes(p.width) ? p.width : "normal";
  root.dataset.color = COLORS.includes(p.color) ? p.color : "amber";
  if (typeof paintAllWho === "function") paintAllWho();   // wide shows both names, narrow cycles
  if (typeof paintBar === "function") paintBar();
}
const effectiveTheme = () => root.dataset.theme || (matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark");

/* ---------- markdown: marked (gfm) → dompurify → decorate ---------- */
const PURIFY = { FORBID_TAGS: ["style", "img", "picture", "video", "audio", "iframe", "form", "button", "textarea", "select", "svg", "math"],
                 FORBID_ATTR: ["style", "id"], ALLOW_DATA_ATTR: false };
if (window.DOMPurify) {
  DOMPurify.addHook("afterSanitizeAttributes", node => {
    if (node.tagName === "A") {
      const href = node.getAttribute("href") || "";
      if (/^https?:\/\//i.test(href)) { node.setAttribute("target", "_blank"); node.setAttribute("rel", "noopener noreferrer"); }
      else node.removeAttribute("href");
    }
    if (node.tagName === "INPUT" && node.getAttribute("type") !== "checkbox") node.remove();
    if (node.tagName !== "CODE") node.removeAttribute("class");   // only code keeps its language-* class
  });
}

function decorate(frag, sources) {
  // task list checkboxes → [x] / [ ]
  for (const box of frag.querySelectorAll("input[type=checkbox]")) {
    const s = document.createElement("span");
    s.className = "box" + (box.hasAttribute("checked") ? " on" : "");
    s.textContent = box.hasAttribute("checked") ? "[x]" : "[ ]";
    box.closest("li")?.classList.add("task");
    box.replaceWith(s);
  }
  // tables scroll sideways inside their own box
  for (const t of frag.querySelectorAll("table")) {
    const w = document.createElement("div"); w.className = "tablewrap"; t.replaceWith(w); w.append(t);
  }
  // code blocks get a bar: language, line count, copy, and expand for long ones
  for (const code of frag.querySelectorAll("pre > code")) {
    const pre = code.parentElement;
    const lang = ((/language-([\w+#.-]+)/.exec(code.className) || [])[1] || "").toLowerCase();
    code.className = lang ? "language-" + lang : "";
    const lines = code.textContent.replace(/\n$/, "").split("\n").length;
    const wrap = el("code" + (lines > COLLAPSE_LINES ? " collapsed" : ""));
    wrap.append(el("codebar",
      `<span>${esc(lang || "text")}${lines > 1 ? " · " + lines + " lines" : ""}</span><span class="acts">` +
      (lines > COLLAPSE_LINES ? `<button type="button" data-expand>show all</button>` : "") +
      `<button type="button" data-copy>copy</button></span>`));
    pre.replaceWith(wrap); wrap.append(pre);
  }
  // /commands mentioned in an answer (as text or `code`) become highlighted, clickable chips
  const cmdNames = (typeof CMDS !== "undefined" ? CMDS : []).map(c => c[0]).join("|");
  if (cmdNames) {
    const reCmd = new RegExp(`(^|[^\\w/])(\\/(?:${cmdNames}))(?![\\w/])`, "g");
    const reWhole = new RegExp(`^\\/(?:${cmdNames})(\\s+\\w+)?$`);
    const chip = cmd => {
      const b = document.createElement("button");
      b.type = "button"; b.className = "cmdref"; b.dataset.cmd = cmd; b.textContent = cmd;
      return b;
    };
    for (const code of frag.querySelectorAll(":not(pre) > code")) {
      const t = code.textContent.trim();
      if (reWhole.test(t)) code.replaceWith(chip(t));
    }
    const cw = document.createTreeWalker(frag, NodeFilter.SHOW_TEXT, {
      acceptNode: n => n.parentElement?.closest("code, pre, a, button") ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT,
    });
    const cmdHits = [];
    while (cw.nextNode()) { reCmd.lastIndex = 0; if (reCmd.test(cw.currentNode.data)) cmdHits.push(cw.currentNode); }
    for (const node of cmdHits) {
      reCmd.lastIndex = 0;
      const out = document.createDocumentFragment();
      let last = 0, m;
      while ((m = reCmd.exec(node.data))) {
        const at = m.index + m[1].length;
        out.append(node.data.slice(last, at), chip(m[2]));
        last = at + m[2].length;
      }
      out.append(node.data.slice(last));
      node.replaceWith(out);
    }
  }
  // [n] citations → links to the matching source, outside code and existing links
  const walker = document.createTreeWalker(frag, NodeFilter.SHOW_TEXT, {
    // top-level text nodes have no parent element, so guard before closest()
    acceptNode: n => n.parentElement?.closest("code, pre, a") ? NodeFilter.FILTER_REJECT : (/\[\d+(\s*,\s*\d+)*\]/.test(n.data) ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_SKIP),
  });
  const hits = []; while (walker.nextNode()) hits.push(walker.currentNode);
  for (const node of hits) {
    // [3] and also [1, 2] (some models group them): each number becomes its own link
    const parts = node.data.split(/(\[\d+(?:\s*,\s*\d+)*\])/);
    const out = document.createDocumentFragment();
    for (const p of parts) {
      const nums = /^\[[\d,\s]+\]$/.test(p) ? p.slice(1, -1).split(",").map(n => +n.trim()) : null;
      if (nums && nums.every(n => sources[n - 1])) {
        for (const n of nums) {
          const src = sources[n - 1], a = document.createElement("a");
          a.className = "cite"; a.href = safeUrl(src.url); a.target = "_blank"; a.rel = "noopener noreferrer";
          a.title = src.title || host(src.url); a.textContent = `[${n}]`;
          out.append(a);
        }
      } else if (p) out.append(p);
    }
    node.replaceWith(out);
  }
  return frag;
}

function renderMarkdown(src, sources, images) {
  // ![caption](img:N) places picture N of the image search inline. it becomes a plain-text marker here and an element
  // after sanitizing, so no model-written url ever reaches an <img>: only poof's own signed proxy paths do.
  src = src.replace(/!\[([^\]\n]{0,120})\]\(img:(\d{1,2})\)/g, (_, alt, n) => `\n\n\u2063POOFIMG${n}\u2063${alt.replace(/\u2063/g, "")}\u2063\n\n`);
  const t = document.createElement("template");
  if (window.marked && window.DOMPurify) t.innerHTML = DOMPurify.sanitize(marked.parse(src, { gfm: true, breaks: false }), PURIFY);
  else t.innerHTML = `<p>${esc(src).replace(/\n/g, "<br>")}</p>`;   // libraries failed to load: plain text, still safe
  inlineImages(t.content, images || []);
  return decorate(t.content, sources);
}

function inlineImages(frag, images) {
  for (const p of [...frag.querySelectorAll("p")]) {
    const m = /^\u2063POOFIMG(\d+)\u2063([^\u2063]*)\u2063$/.exec(p.textContent.trim());
    if (!m) continue;
    const img = images[+m[1] - 1];
    if (!img || typeof img.thumb !== "string" || !img.thumb.startsWith("/api/img?")) { p.remove(); continue; }
    const fig = document.createElement("figure"); fig.className = "inimg";
    const link = document.createElement("a");
    link.href = safeUrl(img.url); link.target = "_blank"; link.rel = "noopener noreferrer";
    const pic = document.createElement("img");
    pic.src = PROXY(img.full) ? img.full : img.thumb; pic.alt = m[2] || img.title || ""; pic.decoding = "async"; pic.referrerPolicy = "no-referrer";
    pic.addEventListener("error", () => { if (PROXY(img.full) && pic.src.endsWith(img.full)) pic.src = img.thumb; else fig.remove(); });
    noUpscale(pic, fig);
    // caption shows once the picture is there (streaming redraws reuse the loaded state, so no flicker)
    if (loadedImg.has(pic.src)) fig.classList.add("ld");
    pic.addEventListener("load", () => { loadedImg.add(pic.src); fig.classList.add("ld"); }, { once: true });
    zoomable(pic, images.filter(x => PROXY(x.thumb)), images.filter(x => PROXY(x.thumb)).indexOf(img));
    link.append(pic);
    const cap = document.createElement("figcaption");
    cap.textContent = `img ${m[1]} · ` + (m[2] ? m[2] + " · " : "") + host(img.url);
    cap.title = cap.textContent;
    fig.append(link, cap);
    p.replaceWith(fig);
  }
}

/* ---------- syntax highlight (lazy, self-hosted) ---------- */
let hlLoad = null;
async function highlight(scope) {
  const blocks = [...scope.querySelectorAll("pre code:not(.language-mermaid)")];
  if (!blocks.length) return;
  try {
    await (hlLoad ||= loadScript("assets/vendor/highlight.min.js"));
    for (const b of blocks) {
      const lang = (/language-(\S+)/.exec(b.className) || [])[1];
      if (lang && !hljs.getLanguage(lang)) b.removeAttribute("class");
      hljs.highlightElement(b);
    }
  } catch { /* plain code is fine */ }
}

/* ---------- diagrams: ```mermaid blocks become svg, drawn in poof's own colours and font ---------- */
// the library is ~700 KB compressed, so it loads only the first time an answer actually contains a diagram
let mermaidLoad = null, diagramId = 0;
async function diagrams(scope) {
  const blocks = [...scope.querySelectorAll("pre code.language-mermaid")];
  if (!blocks.length) return;
  try {
    await (mermaidLoad ||= loadScript("assets/vendor/mermaid.tiny.js"));
  } catch { return; }   // offline or blocked: the source stays visible as code
  const css = getComputedStyle(root), v = n => css.getPropertyValue(n).trim();
  const acc = v("--accent"), fg = v("--fg"), dim = v("--dim"), bg = v("--bg"), panel = v("--panel"), faint = v("--faint");
  const tint = `color-mix(in srgb, ${acc} 14%, ${bg})`;   // node fill: a whisper of the accent on the page colour
  mermaid.initialize({
    startOnLoad: false, securityLevel: "strict", theme: "base", fontFamily: v("--mono"),
    flowchart: { curve: "basis", padding: 14, nodeSpacing: 36, rankSpacing: 44, htmlLabels: true },
    sequence: { actorMargin: 60, boxMargin: 8, messageMargin: 34, mirrorActors: false, showSequenceNumbers: false },
    mindmap: { padding: 12 },
    themeVariables: {
      darkMode: effectiveTheme() === "dark", background: panel, fontSize: "13px",
      dropShadow: "none", useGradient: false, nodeShadow: false,
      primaryColor: bg, primaryTextColor: fg, primaryBorderColor: acc, secondaryColor: bg, tertiaryColor: panel,
      lineColor: dim, textColor: fg, noteBkgColor: bg, noteTextColor: fg, noteBorderColor: faint,
      edgeLabelBackground: panel, clusterBkg: "transparent", clusterBorder: faint,
      actorBkg: bg, actorBorder: acc, actorTextColor: fg, signalColor: dim, signalTextColor: fg, activationBkgColor: tint,
    },
    // terminal look: thin accent outlines, softly tinted boxes, rounded corners, quiet dashed groups
    themeCSS: `
      .node rect, .node polygon, .node circle, .node ellipse, .node path { fill: ${tint} !important; stroke: ${acc} !important; stroke-width: 1.2px !important; }
      .node rect { rx: 6px; ry: 6px; }
      *, *::before, *::after { filter: none !important; box-shadow: none !important; text-shadow: none !important; }
      .note { fill: ${panel} !important; stroke: ${faint} !important; stroke-width: 1px !important; rx: 4px; }
      .noteText, .noteText > tspan { fill: ${fg} !important; }
      .nodeLabel, .label, .actor, text.actor > tspan { color: ${fg} !important; fill: ${fg} !important; font-size: 13px; }
      .edgePath .path, .flowchart-link { stroke: ${dim} !important; stroke-width: 1.3px !important; }
      .arrowheadPath, marker path { fill: ${dim} !important; stroke: ${dim} !important; }
      .edgeLabel, .edgeLabel p, .edgeLabel rect { background: ${panel} !important; fill: ${panel} !important; color: ${dim} !important; font-size: 12px; }
      .cluster rect { fill: transparent !important; stroke: ${faint} !important; stroke-dasharray: 4 3; rx: 8px; ry: 8px; }
      .cluster-label .nodeLabel, .cluster text { color: ${dim} !important; fill: ${dim} !important; }
      .actor { fill: ${tint} !important; stroke: ${acc} !important; rx: 6px; }
      .actor-line { stroke: ${faint} !important; stroke-dasharray: 3 3; }
      .messageLine0, .messageLine1 { stroke: ${dim} !important; stroke-width: 1.3px; }
      .messageText { fill: ${fg} !important; font-size: 13px; }
      .mindmap-node rect, .mindmap-node circle, .mindmap-node path { fill: ${tint} !important; stroke: ${acc} !important; }
    `,
  });
  for (const code of blocks) {
    const wrap = code.closest(".code");
    if (!wrap) continue;
    try {
      const { svg } = await mermaid.render("poof-diagram-" + (++diagramId), code.textContent);
      const view = document.createElement("div");
      view.className = "diagram";
      view.innerHTML = svg;   // mermaid's strict mode sanitizes labels and drops scripts and links
      wrap.classList.add("as-diagram");
      wrap.querySelector("pre").before(view);
      view.querySelectorAll("filter").forEach(f => f.remove());   // no drop shadows or glows, whatever the theme asks for
      view.querySelectorAll("[filter]").forEach(n => n.removeAttribute("filter"));
      colorize(view);
      view.insertAdjacentHTML("afterend",
        '<div class="diagram-acts"><button type="button" data-source>show source</button><button type="button" data-copy>copy</button></div>');
    } catch { /* the model wrote invalid diagram syntax: keep it as code */ }
    document.querySelectorAll('[id^="dpoof-diagram"], [id^="poof-diagram"]').forEach(n => { if (!n.closest(".diagram")) n.remove(); });
  }
}

// each box gets its own colour from the theme's palette (accent, then the code colours), tinted on the page colour
function colorize(view) {
  const css = getComputedStyle(root), bg = css.getPropertyValue("--bg").trim();
  const palette = ["--accent", "--hl-fn", "--hl-str", "--hl-num", "--hl-type", "--hl-kw"].map(n => css.getPropertyValue(n).trim());
  const paint = (el, i) => {
    const c = palette[i % palette.length];
    for (const shape of el.querySelectorAll("rect, polygon, circle, ellipse, path.basic, path.label-container")) {
      shape.style.setProperty("fill", `color-mix(in srgb, ${c} 16%, ${bg})`, "important");
      shape.style.setProperty("stroke", c, "important");
    }
  };
  view.querySelectorAll(".node, .mindmap-node").forEach(paint);
  // sequence diagrams: one colour per participant, the same at the top of its lifeline and any repeat
  const names = new Map();
  for (const actor of view.querySelectorAll("rect.actor")) {
    const name = actor.getAttribute("name") || actor.parentNode?.textContent || "";
    if (!names.has(name)) names.set(name, names.size);
    const c = palette[names.get(name) % palette.length];
    actor.style.setProperty("fill", `color-mix(in srgb, ${c} 16%, ${bg})`, "important");
    actor.style.setProperty("stroke", c, "important");
  }
}

// a row of source images above the answer. the images come through poof's own /api/img proxy (signed links), so the
// news sites never see the reader. a picture that fails to load just disappears.
function showThumbs(turn, answerEl, sources) {
  turn.querySelector(".thumbs")?.remove();
  if (turn.querySelector(".imgrid")) return;   // asked for pictures: the image grid already shows them
  const picks = sources.map((s, i) => ({ s, n: i + 1 })).filter(x => typeof x.s.thumb === "string" && x.s.thumb.startsWith("/api/img?")).slice(0, 4);
  if (!picks.length) return;
  const row = document.createElement("div");
  row.className = "thumbs";
  for (const { s, n } of picks) {
    const link = document.createElement("a");
    link.href = safeUrl(s.url); link.target = "_blank"; link.rel = "noopener noreferrer";
    link.title = `[${n}] ${s.title || host(s.url)}`;
    const img = document.createElement("img");
    img.src = s.thumb; img.alt = ""; img.loading = "lazy"; img.decoding = "async"; img.referrerPolicy = "no-referrer";
    const drop = () => { link.remove(); if (row.querySelectorAll("a").length === 0) row.remove(); };
    img.addEventListener("error", drop);
    img.addEventListener("load", () => { if (img.naturalWidth < 40 || img.naturalHeight < 40) drop(); });   // "no cover" placeholders are 1×1
    zoomable(img, picks.map(x => ({ thumb: x.s.thumb, url: x.s.url, title: x.s.title })), picks.indexOf(picks.find(x => x.s === s)));
    const num = document.createElement("span");
    num.className = "num"; num.textContent = String(n);
    link.append(img, num);
    row.append(link);
  }
  answerEl.before(row);
}

// "show me pictures of…": a grid of web image results, each linking to the page it came from. same private proxy.
function showImages(turn, answerEl, images) {
  turn.querySelector(".imgrid")?.remove();
  const picks = images.filter(x => typeof x.thumb === "string" && x.thumb.startsWith("/api/img?")).slice(0, 8);
  if (!picks.length) return;
  const grid = document.createElement("div");
  grid.className = "imgrid";
  for (const [i, p] of picks.entries()) {
    const link = document.createElement("a");
    link.href = safeUrl(p.url); link.target = "_blank"; link.rel = "noopener noreferrer";
    link.title = p.title ? `${p.title} · ${host(p.url)}` : host(p.url);
    const img = document.createElement("img");
    img.src = p.thumb; img.alt = p.title || ""; img.loading = "lazy"; img.decoding = "async"; img.referrerPolicy = "no-referrer";
    const drop = () => { link.remove(); if (grid.querySelectorAll("a").length === 0) grid.remove(); };
    img.addEventListener("error", drop);
    img.addEventListener("load", () => { if (img.naturalWidth < 40 || img.naturalHeight < 40) drop(); });
    zoomable(img, picks, i);
    const num = document.createElement("span");
    num.className = "num"; num.textContent = String(images.indexOf(p) + 1);
    link.append(img, num);
    grid.append(link);
  }
  answerEl.before(grid);
}

// zoom view for any picture poof shows. click a picture: big view; arrows or ← → move through that answer's
// pictures; esc, a click outside or × closes; the caption is just the source site, the picture's size and its place in the set; the site link opens the page the picture came from.
const PROXY = p => typeof p === "string" && p.startsWith("/api/img?");
function zoomable(img, items, i) {
  img.addEventListener("click", e => { e.preventDefault(); openZoom(items, i, img); });
  img.closest("a")?.addEventListener("click", e => { if (e.target === img) e.preventDefault(); });
}
// never draw a picture bigger than it really is (a 200px thumbnail stretched to 32rem is a blur), and drop
// inline pictures too small to read
function noUpscale(img, fig) {
  img.style.maxWidth = "";
  img.addEventListener("load", () => {
    const w = img.naturalWidth;
    if (fig && w && w < 160) { fig.remove(); return; }
    if (w) img.style.maxWidth = `min(100%, ${w}px)`;
  }, { once: true });
}
const loadedImg = new Set();
let zoom = null;
function openZoom(items, start, opener) {
  closeZoom();
  const box = document.createElement("div");
  box.className = "zoom"; box.setAttribute("role", "dialog"); box.setAttribute("aria-modal", "true"); box.setAttribute("aria-label", "picture");
  box.innerHTML = '<button type="button" class="zx" aria-label="close">×</button><button type="button" class="zp" aria-label="previous">‹</button>' +
    '<figure><img alt=""><figcaption><a target="_blank" rel="noopener noreferrer"></a><span class="zs"></span><span class="zn"></span></figcaption></figure>' +
    '<button type="button" class="zf" aria-label="next">›</button>';
  const img = box.querySelector("img"), size = box.querySelector(".zs"), link = box.querySelector("figcaption a"), count = box.querySelector(".zn");
  let i = start;
  const show = () => {
    const it = items[i];
    img.src = PROXY(it.full) ? it.full : it.thumb; img.alt = it.title || "";
    img.onerror = () => { if (img.src.endsWith(it.full) && PROXY(it.thumb)) img.src = it.thumb; };   // full size failed: the thumbnail
    noUpscale(img);
    size.textContent = "";
    img.addEventListener("load", () => { if (img.naturalWidth) size.textContent = `${img.naturalWidth}×${img.naturalHeight}`; }, { once: true });
    link.href = safeUrl(it.url); link.textContent = host(it.url) + " ↗"; link.title = it.url;
    count.textContent = items.length > 1 ? `${i + 1}/${items.length}` : "";
    box.querySelector(".zp").hidden = box.querySelector(".zf").hidden = items.length < 2;
  };
  const step = d => { i = (i + d + items.length) % items.length; show(); };
  box.querySelector(".zx").onclick = closeZoom;
  box.querySelector(".zp").onclick = () => step(-1);
  box.querySelector(".zf").onclick = () => step(1);
  box.addEventListener("click", e => { if (e.target === box || e.target.tagName === "FIGURE") closeZoom(); });
  const keys = e => {
    if (e.key === "Escape") { e.stopImmediatePropagation(); closeZoom(); }
    else if (e.key === "ArrowRight") step(1);
    else if (e.key === "ArrowLeft") step(-1);
  };
  document.addEventListener("keydown", keys, true);
  zoom = { box, keys, opener };
  document.body.append(box); show();
  box.querySelector(".zx").focus();
}
function closeZoom() {
  if (!zoom) return;
  document.removeEventListener("keydown", zoom.keys, true);
  zoom.box.remove(); zoom.opener?.focus?.(); zoom = null;
}

/* ---------- bot check: one turnstile pass buys a short session cookie from the server ---------- */
let session = null;
function ensureSession(force = false) {
  if (DEMO || !TURNSTILE_SITEKEY) return Promise.resolve();
  if (session && !force) return session;
  session = (async () => {
    await loadScript("https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit");
    const box = $("#ts"); box.replaceChildren();
    const token = await new Promise((res, rej) => turnstile.render(box, {
      sitekey: TURNSTILE_SITEKEY, appearance: "interaction-only", theme: effectiveTheme(),
      callback: res, "error-callback": () => rej(new Error("bot check failed. reload the page and try again.")),
    }));
    const r = await fetch("/api/session", { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ token }) });
    box.replaceChildren();
    if (!r.ok) throw new Error("bot check failed. reload the page and try again.");
  })();
  session.catch(() => { session = null; });
  return session;
}

/* ---------- streaming ---------- */
class HttpError extends Error { constructor(status, retry) { super("http " + status); this.status = status; this.retry = retry; } }

async function* sseStream(body, signal) {
  await ensureSession();
  let res = await fetch("/api/ask", { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body), signal });
  if (res.status === 401 && TURNSTILE_SITEKEY) {   // session expired: one fresh bot check, then retry once
    await ensureSession(true);
    res = await fetch("/api/ask", { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body), signal });
  }
  if (!res.ok || !res.body) throw new HttpError(res.status, retryAfter(res.headers.get("retry-after")));
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += value;
    let i;
    while ((i = buf.indexOf("\n\n")) >= 0) {
      const chunk = buf.slice(0, i); buf = buf.slice(i + 2);
      const data = chunk.split("\n").filter(l => l.startsWith("data:")).map(l => l.slice(5).trimStart()).join("\n");
      if (data) yield JSON.parse(data);
    }
  }
}

function errorText(e) {
  if (e instanceof HttpError) {
    if (e.status === 429) return null;   // handled with a countdown
    if (e.status === 503) return "every model is busy right now. try again in a moment, or switch with /mode quick.";
    if (e.status === 413) return "that question is too long. shorten it and try again.";
    if (e.status >= 500) return `the server had a problem (${e.status}). try again.`;
    return `request failed (${e.status}). try again.`;
  }
  if (e instanceof TypeError) return navigator.onLine ? "can't reach poof. check your connection and try again." : "you're offline. reconnect and press retry.";
  return e.message || "something broke. try again.";
}

function countdown(box, secs) {
  const line = el("err");
  box.append(line);
  const tick = () => {
    line.textContent = secs > 0 ? `rate limit hit. you can ask again in ${secs}s.` : "ready. press retry.";
    if (secs-- > 0) setTimeout(tick, 1000);
  };
  tick();
}

/* ---------- ask ---------- */
const hist = []; let hi = 0, busy = null, clearing = false;
// the round button next to the prompt: send, and stop while an answer streams (phones have no esc key)
const go = $("#go");
function setBusy(v) {
  busy = v;
  go.textContent = v ? "stop" : "send";
  go.setAttribute("aria-label", v ? "stop the answer" : "send");
  go.classList.toggle("stop", !!v);
}
go.addEventListener("click", e => {
  e.preventDefault();
  if (busy) busy.abort(); else submit();
  if (!touch()) input.focus({ preventScroll: true });   // phones: leave the keyboard closed after sending
});
// follow-up target: the answer the next question builds on. set with "follow up" under an answer (or a leading +),
// shown as a chip above the prompt, and it moves to each new answer in the thread until × or esc clears it.
let follow = null;
function setFollow(turn) {
  follow = turn && turn.isConnected ? turn : null;
  const chip = $("#ctx");
  chip.hidden = !follow;
  log.querySelectorAll(".turn.following").forEach(t => t.classList.remove("following"));
  if (follow) { follow.classList.add("following"); chip.querySelector(".cq").textContent = follow._q; }
  input.placeholder = follow ? "ask a follow-up…" : "ask anything…";
}

async function ask(rawQ, ctxTurn, retryOf) {
  const { followup, q } = parseFollowup(rawQ);
  const prev = ctxTurn !== undefined ? ctxTurn : (followup ? (follow || [...log.querySelectorAll(".turn")].pop()) : follow);
  if (followup && !prev) sys("nothing to follow up on yet, so this is a fresh question.");
  // follow-ups carry the previous answer and the model that wrote it, so the same model is tried first
  // and the earlier turns of the thread, so a chain of follow-ups keeps its topic
  const thread = prev && prev._md ? threadOf(prev) : [];
  const context = prev && prev._md ? { q: prev._q, a: prev._md.slice(0, CONTEXT_CHARS), ...(prev._ref ? { ref: prev._ref } : {}), ...(thread.length ? { thread } : {}), ...(prev._page ? { page: prev._page } : {}) } : null;

  const ctrl = new AbortController(); setBusy(ctrl);
  $("#examples").hidden = true;
  if (matchMedia("(max-width:560px)").matches) log.querySelector(".welcome")?.remove();   // phones: room for the answer
  const turn = el("turn"), qEl = el("q" + (context ? " fu" : "")), a = el("a"), meta = el("meta");
  qEl.textContent = q;
  // copy / edit for the question itself, same quiet text buttons as the footer; shown on hover
  const qa = document.createElement("span");
  qa.className = "qa";
  qa.innerHTML = '<button type="button" data-act="qcopy">copy</button> · <button type="button" data-act="qedit">edit</button>';
  qEl.append(qa);
  turn._q = q; turn._ctx = prev || null;   // the question buttons work while the answer streams
  turn.append(qEl, a, meta); log.append(turn); toBottom();

  const t0 = performance.now();
  // the status line counts seconds once a wait gets noticeable, so a slow answer never looks frozen
  let statusText = "starting";
  const paintStatus = () => {
    const s = Math.floor((performance.now() - t0) / 1000);
    a.innerHTML = `<span class="status"><span class="spin"></span> ${esc(statusText)}${s >= 2 ? ` <span class="el">${s}s</span>` : ""}</span>`;
  };
  paintStatus();
  const ticker = setInterval(() => { if (!text) paintStatus(); }, 1000);
  let images = [];
  let text = "", sources = [], model = "", mode = "", auto = false, failed = null;
  let tFirst = 0, tLast = 0, outTokens = 0, frame = 0;
  let provider = "", ref = "", route = null, page = "", cut = false;
  const showWho = (m, p) => {   // while streaming: spinner and the model that is answering
    provider = p || provider;
    meta.innerHTML = `─ <span class="spin"></span> ${esc(shortModel(m))} ─`;
  };
  // smooth typing: tokens arrive in bursts, so text goes into a buffer and is revealed a few characters per
  // frame. the pace scales with the backlog (~0.2s to catch up), so fast models still feel instant.
  let revealed = 0, streaming = true, drained = null;
  const pump = () => {
    frame = 0;
    const backlog = text.length - revealed;
    if (backlog > 0) {
      revealed = reducedMotion() ? text.length : Math.min(text.length, revealed + Math.max(streaming ? 2 : 6, Math.ceil(backlog / (streaming ? 12 : 4))));
      const stick = nearBottom();
      a.replaceChildren(renderMarkdown(text.slice(0, revealed), sources, images), cursorEl());
      if (stick) toBottom(); else paintJump();
    }
    if (revealed < text.length || streaming) frame = requestAnimationFrame(pump);
    else if (drained) drained();
  };

  const body = { q, mode: currentMode(), ...(currentWeb() !== "auto" ? { web: currentWeb() } : {}),
                 ...(context ? { context } : {}), ...(retryOf ? { retry: retryOf } : {}) };   // retry skips the server's answer cache
  try {
    const stream = DEMO ? window.poofDemoStream(q, ctrl.signal, body.mode, context) : sseStream(body, ctrl.signal);
    for await (const ev of stream) {
      if (ev.type === "_http") throw new HttpError(ev.status, ev.retryAfter);   // demo only
      if (ev.type === "mode")    { mode = ev.mode || ""; auto = !!ev.auto; }
      if (ev.type === "status")  { statusText = ev.text; if (!text) paintStatus(); }
      if (ev.type === "images")  { images = ev.images || []; showImages(turn, a, images); }
      if (ev.type === "sources") { sources = ev.sources || []; showThumbs(turn, a, sources); }
      if (ev.type === "token")   { tFirst ||= performance.now(); tLast = performance.now(); text += ev.text; frame ||= requestAnimationFrame(pump); }
      if (ev.type === "model")   showWho(ev.model, ev.provider);
      if (ev.type === "done")    { cut = !!ev.cut; page = ev.page || ""; model = ev.model || ""; provider = ev.provider || provider; ref = ev.ref || ""; route = { route: ev.route || "", web: !!ev.web }; outTokens = ev.usage?.output_tokens || 0; }
      if (ev.type === "error")   throw new Error(ev.message);
    }
  } catch (e) { if (!ctrl.signal.aborted) failed = e; }
  clearInterval(ticker);
  // let the typing catch up with what already arrived (skipped when stopped)
  streaming = false;
  if (frame && revealed < text.length && !ctrl.signal.aborted) await new Promise(r => { drained = r; });
  if (frame) cancelAnimationFrame(frame);

  const stopped = ctrl.signal.aborted;
  a.replaceChildren(renderMarkdown(text, sources, images));
  if (failed instanceof HttpError && failed.status === 429) countdown(a, failed.retry);
  else if (failed) a.append(el("err", esc(errorText(failed))));
  else if (stopped && !text) a.append(el("err", "stopped."));
  else if (!text) a.append(el("err", "the model sent back an empty answer. press retry."));
  else if (cut) a.append(el("err", "the answer hit its length limit and stops here. press retry for a fresh one."));
  // list only the sources the answer actually cites, keeping their numbers
  const cited = new Set([...text.matchAll(/\[(\d+(?:\s*,\s*\d+)*)\]/g)].flatMap(m => m[1].split(",").map(n => +n.trim())));
  const shown = sources.map((s, i) => ({ s, n: i + 1 })).filter(x => cited.has(x.n));
  if (shown.length) {
    a.after(el("src", shown.map(({ s, n }) =>
      `<a href="${esc(safeUrl(s.url))}" target="_blank" rel="noopener noreferrer" title="${esc(s.title || s.url)}${s.date ? " · " + esc(s.date) : ""}">[${n}] ${esc(host(s.url))}${s.free ? ' <span class="free">free</span>' : ""}${s.date ? ` <span class="age">${esc(ago(s.date))}</span>` : ""}</a>`).join("")));
  }
  const secs = ((performance.now() - t0) / 1000).toFixed(1);
  const tps = tokRate(text, outTokens, tFirst, tLast);
  const modeTxt = mode ? (auto ? `auto <span class="arr">&gt;</span> ${esc(mode)}` : esc(mode)) : "";
  // two groups so a narrow screen wraps between them, never inside them: what happened, then what you can do
  const stat = [`─ ${secs}s`, tps, modeTxt, model && `<span class="who" title="${esc([model, provider].filter(Boolean).join(" · "))}" data-names="${esc(JSON.stringify([shortModel(model), shortProvider(provider)].filter(Boolean)))}">${esc(shortModel(model))}</span>`, context && "follow-up", stopped && "stopped"];
  const acts = [text && '<button type="button" data-act="follow">follow up</button>', text && '<button type="button" data-act="copy">copy</button>', '<button type="button" data-act="retry">retry</button> ─'];
  meta.innerHTML = `<span class="st">${stat.filter(Boolean).join(" · ")} ·</span> <span class="acts">${acts.filter(Boolean).join(" · ")}</span>`;
  turn._src = shown;
  turn._q = q; turn._md = text; turn._ctx = prev || null; turn._ref = ref; turn._route = route;
  turn._page = page || (prev && prev._page) || "";   // a thread keeps reading the page it started from
  if (follow || context) setFollow(text ? turn : (prev || null));   // a thread keeps going from its newest answer
  const who = meta.querySelector(".who");
  if (who) paintWho(who, whoTick);
  highlight(a);
  diagrams(a);
  if (text) announce("answer ready. " + a.textContent.slice(0, 400));
  else if (failed) announce(a.textContent);
  setBusy(null);
}

// "today", "yesterday", "3d ago", or the date itself past a month
function ago(iso) {
  const days = Math.floor((Date.now() - Date.parse(iso + "T00:00:00Z")) / 864e5);
  if (!(days >= 0)) return iso;
  return days === 0 ? "today" : days === 1 ? "yesterday" : days < 31 ? `${days}d ago` : iso;
}

/* ---------- clipboard ---------- */
// what "copy" puts on the clipboard: the answer, then the sources it cites, so the [n] marks still mean something
function answerText(t) {
  const src = (t._src || []).map(({ s, n }) => `[${n}] ${s.title ? s.title + " - " : ""}${s.url}`);
  return t._md + (src.length ? "\n\nsources\n" + src.join("\n") : "");
}
function copy(text, btn) {
  const label = btn.textContent;
  const done = msg => { btn.textContent = msg; setTimeout(() => (btn.textContent = label), 1200); };
  navigator.clipboard.writeText(text).then(() => done("copied"), () => done("copy blocked"));
}

/* ---------- commands ---------- */
const lastTurn = () => [...log.querySelectorAll(".turn")].pop();
const link = url => `<a href="${esc(url)}" target="_blank" rel="noopener noreferrer">${esc(url.replace(/^https?:\/\//, ""))}</a>`;

const commands = {
  help: () => {
    // built from CMDS so help, autocomplete and options never drift apart
    const optsOf = c => c[2] ? (c[2].length ? `[${c[2].join("|")}]` : "<text>") : "";
    const w = Math.max(...CMDS.map(c => c[0].length + 1 + (optsOf(c) ? optsOf(c).length + 1 : 0))) + 2;
    sys(CMDS.map(c => {
      const o = optsOf(c), plain = "/" + c[0] + (o ? " " + o : "");
      return `<b>/${esc(c[0])}</b>${o ? ' <span style="opacity:.7">' + esc(o) + "</span>" : ""}${" ".repeat(w - plain.length)}${esc(c[1])}`;
    }).join("\n") +
    "\n\n<b>follow up</b>   tap it under an answer to ask about that answer (or start a question with +). × or esc ends it" +
    "\n<b>/mode learn /web off</b>   run several commands at once" +
    "\n\nenter send · shift+enter newline · tab complete · up/down recall · esc stop or clear line · ctrl+l clear");
  },
  clear: async () => {
    if (busy) busy.abort();
    if (clearing) return;
    clearing = true;
    await wipeLog();
    setFollow(null);
    clearing = false;
    input.focus();
  },
  retry: () => { const t = lastTurn(); t ? ask(t._q, t._ctx, t._route || {}) : sys("nothing to retry yet."); },
  copy: () => {
    const t = lastTurn();
    if (!t || !t._md) return sys("nothing to copy yet.");
    navigator.clipboard.writeText(answerText(t)).then(() => sys("copied last answer."), () => sys("clipboard blocked by the browser."));
  },
  theme: arg => {
    prefs.theme = THEMES.includes(arg) ? arg : (effectiveTheme() === "dark" ? "light" : "dark");
    applyPrefs(); savePrefs(); sys(`theme: <b>${esc(prefs.theme)}</b>`);
  },
  web: arg => {
    if (!WEBS.includes(arg)) return sys(`usage: /web auto | on | off · now <b>${currentWeb()}</b>`);
    prefs.web = arg; savePrefs(); paintMode();
    sys(`web: <b>${arg}</b> · ` + {
      auto: "poof decides per question whether to search.",
      on: "every question searches the web, whatever the mode.",
      off: "no question searches the web; answers come from the model only.",
    }[arg]);
  },
  color: arg => {
    if (!COLORS.includes(arg)) return sys("usage: /color amber | mint | sky | rose | mono");
    prefs.color = arg; applyPrefs(); savePrefs(); sys(`color: <b>${arg}</b>`);
  },
  size: arg => {
    if (!SIZES.includes(arg)) return sys("usage: /size xs | s | m | l | xl");
    prefs.size = arg; applyPrefs(); savePrefs(); sys(`size: <b>${arg}</b>`);
  },
  width: arg => {
    if (!WIDTHS.includes(arg)) return sys("usage: /width " + WIDTHS.join(" | "));
    prefs.width = arg; applyPrefs(); savePrefs(); sys(`width: <b>${arg}</b>`);
  },
  mode: arg => {
    if (arg) {
      if (!MODES.some(m => m.id === arg)) return sys(`unknown mode <b>${esc(arg)}</b>. type /mode to see the list.`);
      prefs.mode = arg; savePrefs(); paintMode();
      return sys(`mode: <b>${esc(arg)}</b> · ${esc(MODE_INFO[arg] || MODES.find(m => m.id === arg).desc)}`);
    }
    const cur = currentMode();
    sys("modes (current marked with ›):\n\n" +
      MODES.map(m => `${m.id === cur ? '<span style="color:var(--accent)">›</span>' : " "} <b>${esc(m.id.padEnd(8))}</b>${esc(m.desc)}`).join("\n") +
      "\n\nswitch with /mode &lt;name&gt;. each answer's footer shows the mode and model used.");
  },
  reset: () => {
    setTimeout(paintMode);
    for (const k of Object.keys(prefs)) delete prefs[k];
    try { localStorage.removeItem("poof:prefs"); } catch {}
    applyPrefs(); sys("settings cleared. this browser now stores nothing for poof.");
  },
  poof: async () => {
    if (!DEMO) { try { serverInfo = await (await fetch("/api/config", { cache: "no-store" })).json(); useServerModes(serverInfo); } catch {} }
    const i = serverInfo || {};
    // short names read better: gemma-4-26b, not gemma-4-26b-a4b-it
    const nice = m => String(m).replace(/-a\d+b-it$|-instruct(-fast)?$|-it$/, "").replace(/:free$/, " (free)").replace(/^free$/, "any free model");
    const row = (k, v) => `<div class="k">${esc(k)}</div><div class="v">${v}</div>`;
    const sect = (title, rows) => `<div class="h">${esc(title)}</div>${rows.join("")}`;
    const open = needs().filter(n => !n.by).map(n => esc(n.item)).join(", ");
    const covered = needs().filter(n => n.by && n.by !== "covered").map(n => `${esc(n.item)} by <b>${esc(n.by)}</b>`).join(", ");
    const leads = Object.entries(i.leads || {})
      .map(([m, l]) => `<span class="pair"><span class="m">${esc(m)}</span> ${esc(nice(l.model))}</span>`).join("");
    const html =
      `<div class="title"><b>poof</b> ${esc(i.version || "")} · private one-off finder</div>` +
      `<div class="sub">free · no ads · no accounts · nothing saved</div>` +
      `<div class="grid">` +
      sect("how it answers", [
        row("search", esc(i.search || "unknown")),
        row("routing", esc(i.router || "unknown") + ` <span class="d">picks the mode and web search in auto</span>`),
        row("you", `mode <b>${esc(currentMode())}</b> · web <b>${esc(currentWeb())}</b> <span class="d">· /mode · /web</span>`),
      ]) +
      sect("models", Object.entries(i.models || {}).map(([p, ms]) =>
        `<div class="v full"><span class="d">${esc(p)}</span><br>${ms.map(nice).map(esc).join(", ")}</div>`)
        .concat(Object.keys(i.models || {}).length ? [] : [row("", "no provider reachable")])) +
      sect("who answers each mode", [`<div class="v wide">${leads || "unknown"}</div>`]) +
      sect("keeping it free", [
        row("goal", `${esc($("#fundtxt").textContent || "unknown")} this month <span class="d">· /fund</span>`),
        row("sponsors", `${covered || "none yet"}${open ? ` <span class="d">· open: ${open} · /sponsor</span>` : ""}`),
        row("more", `<span class="d">/privacy · /reset · /feature</span>`),
      ]) +
      `</div>`;
    const blk = el("info", html);
    const last = log.lastElementChild;
    (last && last.classList.contains("cmd") ? last : log).append(blk);
    toBottom();
  },
  privacy: () => sys(
    "<b>what poof keeps: nothing.</b>\n\n" +
    "· no accounts, no history, no analytics, no ads, no tracking scripts.\n" +
    "· every font and script is served from this site. the only outside script is\n" +
    "  cloudflare turnstile, which checks you're not a bot.\n" +
    "· your question goes to our own search server (searxng), the websites it reads,\n" +
    "  and one ai provider, shown while the answer streams. they handle it under\n" +
    "  their own policies, and some free tiers may log prompts, so don't paste secrets.\n" +
    "· your ip address is used in memory to rate limit and is never written to disk.\n" +
    "· answers to repeated questions are kept in server memory for 10 minutes so they\n" +
    "  cost nothing to serve again. follow-ups are never cached. nothing goes to disk.\n" +
    "· a short-lived cookie proves you passed the bot check. it holds no identity.\n" +
    "· this browser keeps only your theme, colour, size, width and mode. /reset clears them.\n" +
    "· close the tab and the conversation is gone. nothing to delete, nothing to leak."),
  fund: () => sys(
    `poof is free, has no ads and keeps no logs. it runs on donations.\n` +
    `this month: <b>${esc($("#fundtxt").textContent)}</b>\n\n` +
    `donate: ${linkOr(links().donate)}\n` +
    `every dollar and every bill is public on the collective's ledger.\n` +
    `run a company? type <b>/sponsor</b> to cover a bill directly.`),
  sponsor: () => {
    const w = [12, 30, 9];
    const row = (a, b, c, d) => esc(a.padEnd(w[0]) + b.padEnd(w[1]) + c.padEnd(w[2])) + d;
    sys(
      `cover one of poof's running costs with credits or by paying the bill.\n` +
      `sponsors are credited in /fund and on the site.\n\n` +
      `<span style="color:var(--dim)">${row("item", "what", "cost", "status")}</span>\n` +
      needs().map(n => row(n.item, n.what, n.cost, n.by ? `<b>${esc(n.by)}</b>` : `<span style="color:var(--accent)">open</span>`)).join("\n") +
      `\n\nget in touch: ${linkOr(links().sponsor)}`);
  },
  feature: (arg, rest) => {
    const idea = (rest || "").trim();
    if (!links().issues) return sys("feature requests open with the public repo. not yet, sorry.");
    const url = links().issues + "?" + new URLSearchParams({
      labels: "feature",
      title: idea ? "feature: " + idea.slice(0, 80) : "feature: ",
      body: (idea ? idea + "\n\n" : "") + "why it would help:\n\n\n---\nsent from poof /feature",
    });
    sys((idea ? `drafted your request: <b>${esc(idea)}</b>\n` : "usage: /feature &lt;your idea&gt;\n") +
        `<a href="${esc(url)}" target="_blank" rel="noopener noreferrer">open it on github</a>  (needs a github account; nothing is sent until you submit there)`);
  },
};

const CMDS = [   // [name, description, options]. options [] = free text.
  ["clear",   "wipe the screen"],
  ["retry",   "ask the last question again"],
  ["copy",    "copy the last answer"],
  ["mode",    "answer mode",                MODES.map(m => m.id)],
  ["web",     "web search: auto, on or off", WEBS],
  ["theme",   "dark, light or auto",        THEMES],
  ["color",   "accent colour",              COLORS],
  ["size",    "text size",                  SIZES],
  ["width",   "content width",              WIDTHS],
  ["privacy", "what poof keeps (nothing)"],
  ["reset",   "clear saved settings"],
  ["fund",    "donate to keep poof running"],
  ["sponsor", "cover a server or api bill"],
  ["feature", "request a feature",          []],
  ["poof",    "about poof: version, models, goal"],
  ["help",    "all commands and keys"],
];

/* ---------- autocomplete, with live preview for /theme /size /width ---------- */
const box = $("#suggest");
const LIVE = ["theme", "size", "width", "color"];
let sug = [], sel = 0, dismissed = false, livePref = null;

function livePreview() {
  const val = livePref && (sug[sel]?.label ?? livePref.typed);
  if (livePref && livePref.values.includes(val)) applyPrefs({ ...prefs, [livePref.name]: val });
  else applyPrefs();
}
function updateSuggest() {
  // several commands can share a line ("/mode learn /web off"): complete only the last one, keep the rest as typed
  const full = input.value, cut = full.lastIndexOf(" /");
  const before = full.startsWith("/") && cut > 0 ? full.slice(0, cut + 1) : "", v = full.slice(before.length);
  const m = !dismissed && full.startsWith("/") && !full.includes("\n") && v.slice(1).match(/^(\S*)(\s+)?(\S*)$/);
  livePref = null;
  if (!m) { sug = []; return renderSuggest(); }
  const [, name, space, arg] = m;
  if (!space) {
    sug = CMDS.filter(c => c[0].startsWith(name.toLowerCase()))
              .map(c => ({ fill: before + "/" + c[0] + (c[2] ? " " : ""), label: "/" + c[0], desc: c[1], args: !!c[2],
                           opts: c[2] ? (c[2].length ? `[${c[2].join("|")}]` : "<text>") : "" }));
  } else {
    const c = CMDS.find(c => c[0] === name.toLowerCase());
    if (c && LIVE.includes(c[0])) livePref = { name: c[0], values: c[2], typed: arg.toLowerCase() };
    sug = c && c[2] ? c[2].filter(a => a.startsWith(arg.toLowerCase()))
                          .map(a => ({ fill: `${before}/${c[0]} ${a}`, label: a, desc: c[0] === "mode" ? MODES.find(m => m.id === a).desc : "", args: false })) : [];
  }
  if (sug.length === 1 && sug[0].fill.trim() === full.trim() && !sug[0].args) sug = [];
  sel = Math.min(sel, Math.max(0, sug.length - 1));
  renderSuggest();
}
function renderSuggest() {
  box.hidden = !sug.length;
  box.innerHTML = sug.map((s, i) =>
    `<div class="opt" role="option" id="opt${i}" data-i="${i}" aria-selected="${i === sel}"><span class="n">${esc(s.label)}</span>` +
    (s.opts ? `<span class="o">${esc(s.opts).replace(/\|/g, "|&#8203;")}</span>` : "") + `<span class="d">${esc(s.desc)}</span></div>`).join("") +
    (sug.length ? '<div class="tip">tab complete · up/down choose · enter run · esc close</div>' : "");
  if (sug.length) input.setAttribute("aria-activedescendant", "opt" + sel); else input.removeAttribute("aria-activedescendant");
  input.setAttribute("aria-expanded", String(!!sug.length));
  livePreview();
}
function acceptSuggest(i, run) {
  const s = sug[i]; if (!s) return;
  input.value = s.fill; grow(); sel = 0;
  input.setSelectionRange(input.value.length, input.value.length);
  if (run && !s.args) submit(); else updateSuggest();
}

/* ---------- input ---------- */
const grow = () => { input.style.height = "auto"; input.style.height = Math.min(input.scrollHeight, 200) + "px"; };
input.addEventListener("input", () => { grow(); dismissed = false; updateSuggest(); });

input.addEventListener("keydown", e => {   // capture: autocomplete keys win over history keys
  if (box.hidden) {
    if (e.key === "Tab" && input.value.startsWith("/")) {   // closed menu: one match completes straight away
      e.preventDefault(); dismissed = false; updateSuggest();
      if (sug.length === 1) acceptSuggest(0, false);
    }
    return;
  }
  const n = sug.length, k = e.key;
  if (k === "ArrowDown") { sel = (sel + 1) % n; renderSuggest(); }
  else if (k === "ArrowUp") { sel = (sel - 1 + n) % n; renderSuggest(); }
  else if (k === "Tab") { acceptSuggest(sel, false); }
  else if (k === "Enter" && !e.shiftKey) {
    const v = input.value.trim(), last = v.slice(v.lastIndexOf("/")), inArgs = /\s/.test(last);
    if (!inArgs && CMDS.some(c => "/" + c[0] === last.toLowerCase())) return;   // full command typed: run it as-is
    acceptSuggest(sel, true);
  }
  else if (k === "Escape") { dismissed = true; sug = []; livePref = null; renderSuggest(); }
  else return;
  e.preventDefault(); e.stopImmediatePropagation();
}, true);
box.addEventListener("mousedown", e => e.preventDefault());   // keep focus in the input
box.addEventListener("click", e => { const o = e.target.closest(".opt"); if (o) acceptSuggest(+o.dataset.i, true); });

// split "/a x /b y" into ["/a x", "/b y"]. a command whose options are free text keeps everything after it.
function splitCommands(q) {
  const parts = [];
  for (const m of q.matchAll(/(?:^|\s)(\/\S+(?:\s+(?!\/)\S+)*)/g)) {
    const name = m[1].slice(1).split(/\s+/)[0].toLowerCase(), c = CMDS.find(c => c[0] === name);
    if (c && c[2] && !c[2].length) { parts.push(q.slice(m.index).trim()); break; }   // e.g. /feature some text /with slashes
    parts.push(m[1]);
  }
  return parts.length ? parts : [q];
}

function submit() {
  const q = input.value.trim();
  if (!q || busy) return;
  if (touch()) input.blur();   // phones: enter or send closes the keyboard, so the answer has the screen
  input.value = ""; grow(); sug = []; livePref = null; renderSuggest();
  if (hist[hist.length - 1] !== q) hist.push(q);
  hi = hist.length;
  if (q.startsWith("/")) {
    const blk = el("cmd"), echo = el("echo"); echo.textContent = q;
    blk.append(echo); log.append(blk); toBottom();
    // "/mode learn /web off" runs each command in turn. free-text commands (/feature) take the rest of the line.
    for (const part of splitCommands(q)) {
      const [name, arg] = part.slice(1).toLowerCase().split(/\s+/);
      const rest = part.slice(1).replace(/^\S+\s*/, "");   // original casing, for free-text commands
      const cmd = commands[name];
      cmd ? cmd(arg, rest) : sys(`unknown command <b>${esc(part)}</b>. try /help`);
    }
    return;
  }
  ask(q);
}
const touch = () => matchMedia("(pointer:coarse)").matches;
$("#form").addEventListener("submit", e => { e.preventDefault(); submit(); });

input.addEventListener("keydown", e => {
  const single = !input.value.includes("\n");
  if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); submit(); }
  else if (e.key === "ArrowUp" && single && hi > 0) { input.value = hist[--hi]; grow(); e.preventDefault(); }
  else if (e.key === "ArrowDown" && single && hi < hist.length) { hi++; input.value = hist[hi] || ""; grow(); e.preventDefault(); }
  else if (e.key === "Escape") { if (busy) busy.abort(); else if (!input.value && follow) setFollow(null); else { input.value = ""; grow(); } }
});
document.addEventListener("keydown", e => {
  if (e.ctrlKey && e.key.toLowerCase() === "l") { e.preventDefault(); commands.clear(); }
  else if (e.key === "Escape" && busy) busy.abort();
  else if (e.key === "/" && document.activeElement !== input) { e.preventDefault(); input.focus(); }
});

log.addEventListener("click", e => {
  const b = e.target.closest("button");
  if (!b) return;
  if (b.dataset.cmd) { input.value = b.dataset.cmd + " "; grow(); input.focus(); updateSuggest(); return; }
  if (b.hasAttribute("data-copy")) copy(b.closest(".code").querySelector("code").textContent, b);
  if (b.hasAttribute("data-source")) {
    const showing = b.closest(".code").classList.toggle("show-source");
    b.textContent = showing ? "show diagram" : "show source";
  }
  if (b.hasAttribute("data-expand")) {
    const c = b.closest(".code"), open = c.classList.toggle("collapsed");
    b.textContent = open ? "show all" : "collapse";
  }
  const turn = b.closest(".turn");
  if (b.dataset.act === "copy" && turn) copy(answerText(turn), b);
  if (b.dataset.act === "qcopy" && turn) copy(turn._q, b);
  if (b.dataset.act === "qedit" && turn && !busy) {   // back into the prompt; a follow-up keeps its thread
    setFollow(turn._ctx || null);
    input.value = turn._q; grow(); input.focus();
    input.setSelectionRange(input.value.length, input.value.length);
  }
  if (b.dataset.act === "follow" && turn) { setFollow(follow === turn ? null : turn); input.focus(); }
  if (b.dataset.act === "retry" && turn && !busy) ask(turn._q, turn._ctx, turn._route || {});
});
$("#ctx").querySelector("button").addEventListener("click", () => { setFollow(null); input.focus(); });
$("#fund").addEventListener("click", e => { e.preventDefault(); commands.fund(); input.focus(); });

// tapping the ">" with an empty prompt opens the command menu, so phones reach /mode, /web and the rest without "/"
$(".prompt label").addEventListener("click", e => {
  if (input.value) return;
  e.preventDefault();
  input.value = "/"; grow(); dismissed = false; input.focus(); updateSuggest();
});
// "↓ latest": shows when you have scrolled up from the newest output
const jump = $("#jump");
function paintJump() { jump.hidden = nearBottom(); }
scroller.addEventListener("scroll", paintJump, { passive: true });
jump.addEventListener("click", () => { scroller.scrollTo({ top: scroller.scrollHeight, behavior: reducedMotion() ? "auto" : "smooth" }); });

// phone keyboards: size the page to the space above the keyboard, so the prompt stays in view and the log keeps
// its place (ios shrinks only the visual viewport; android with interactive-widget resizes the page itself)
if (window.visualViewport) {
  const vv = window.visualViewport;
  const fit = () => {
    if (!touch() || vv.scale > 1.01) return;   // only phone keyboards, never a pinch zoom or a desktop window
    const stick = nearBottom();
    document.body.style.height = vv.height + "px";
    window.scrollTo(0, 0);
    if (stick) toBottom();
  };
  vv.addEventListener("resize", fit);
  input.addEventListener("focus", () => setTimeout(fit, 250));
}

/* ---------- offline indicator ---------- */
const net = () => { $("#net").hidden = navigator.onLine; };
addEventListener("online", net); addEventListener("offline", net);

/* ---------- funding meter ---------- */
async function loadFund() {
  let raised, goal;
  try { ({ raised, goal } = DEMO ? window.poofDemoFund : await (await fetch("/api/fund")).json()); } catch { return; }
  if (!(goal > 0)) return;
  const pct = Math.max(0, Math.min(100, Math.round(raised / goal * 100)));
  const m = $("#meter");
  m.setAttribute("aria-valuenow", String(pct));
  $("#fundtxt").textContent = `$${raised} / $${goal}`;
  $("#fund").hidden = false;

  let g = -1;
  const bar = (p, cells) => {
    const b = asciiBar(p, cells, g);
    const fill = [...b.fill].map((c, i) => (i === b.glintAt ? `<span class="gl">${c}</span>` : esc(c))).join("");
    return `<span class="br">[</span><span class="on">${fill}</span><span class="off">${"-".repeat(b.empty)}</span><span class="br">]</span>`;
  };
  const paint = p => { m.innerHTML = `<span class="long">${bar(p, 10)}</span><span class="short">${bar(p, 5)}</span> <span class="br">${String(p).padStart(3)}%</span>`; };
  if (reducedMotion()) return paint(pct);
  const steps = 20;
  for (let k = 0; k <= steps; k++) { paint(Math.round(pct * k / steps)); await sleep(700 / steps); }   // fill like a download
  setInterval(() => { if (!document.hidden) { g++; paint(pct); } }, 110);                               // then the glint keeps running
}

/* ---------- boot ---------- */
const EXAMPLES = ["latest go release", "eiffel tower pictures", "dns explained, with a diagram", "space news today"];
// the browser bar follows the page background, also after /theme and when the system theme flips
function paintBar() {
  const m = document.querySelector('meta[name="theme-color"]');
  if (m) m.content = getComputedStyle(root).getPropertyValue("--bg").trim() || m.content;
}
matchMedia("(prefers-color-scheme: light)").addEventListener?.("change", paintBar);
// the prompt shows the chosen mode, like a shell prompt: "code >". auto shows just ">".
function paintMode() {
  const m = currentMode(), web = currentWeb(), el = $("#pmode");
  const parts = [m !== "auto" && m, web === "on" && "web", web === "off" && "no web"].filter(Boolean);
  el.hidden = !parts.length;
  el.textContent = parts.length ? parts.join(" · ") + " " : "";
  $("#q").setAttribute("aria-description", parts.length ? "settings: " + parts.join(", ") : "");
}

async function boot() {
  applyPrefs();
  paintBar();
  paintMode();
  net();
  if (DEMO) await loadScript("assets/demo.js");
  else {
    try {
      serverInfo = await (await fetch("/api/config")).json();
      useServerModes(serverInfo);
      paintMode();   // a saved mode that only this server has is valid now
      TURNSTILE_SITEKEY = serverInfo.turnstile_sitekey || "";
    } catch { /* bot check stays off */ }
  }
  loadFund();
  ensureSession().catch(() => {});   // the bot check runs now, quietly, so the first question doesn't wait on it
  // welcome: three short lines that never wrap awkwardly on a phone; phones drop it after the first question
  log.append(el("sys welcome", '<span><b class="wb">poof</b> · ask. answer. poof.</span>' +
    '<span>free · no ads · nothing saved</span>' +
    '<span><b>/help</b> for commands · <b>/fund</b><span class="wide-only"> or <b>/sponsor</b></span> keeps it free</span>' +
    (DEMO ? "<span><b>demo mode</b>: canned answers, no real search.</span>" : "")));
  // a few questions to tap, just above the prompt, until the first question. they assume auto mode.
  if (!DEMO && currentMode() === "auto") {
    const ex = $("#examples");
    ex.innerHTML = '<span class="k">try</span> ' + EXAMPLES.map(x => `<button type="button" data-ask="${esc(x)}">${esc(x)}</button>`).join('<span class="sep"> · </span>');
    ex.hidden = false;
    ex.addEventListener("click", e => { const b = e.target.closest("button[data-ask]"); if (b && !busy) ask(b.dataset.ask); });
  }
  if (DEMO) {   // ?ask= picks the demo question; a value starting with / runs that command
    const first = new URLSearchParams(location.search).get("ask") || "how to reverse a string in go";
    if (first.startsWith("/")) { input.value = first; submit(); } else ask(first);
  }
}
boot();
})();
