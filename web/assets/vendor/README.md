# vendored files

Served from poof itself so no visitor request reaches a third-party CDN.

| file | source | license |
|---|---|---|
| marked.min.js | marked 18.2.1 (`lib/marked.umd.js`, minified by jsDelivr) | MIT |
| purify.min.js | DOMPurify 3.4.18 (`dist/purify.min.js`) | Apache-2.0 or MPL-2.0 |
| mermaid.tiny.js | @mermaid-js/tiny 12.2.0 (`dist/mermaid.tiny.js`), loaded only when an answer has a diagram | MIT |
| highlight.min.js | highlight.js 11.11.1 (`@highlightjs/cdn-assets`, common languages) | BSD-3-Clause |
| ../fonts/lilex-*.woff2 | Lilex 5.3.0 via @fontsource/lilex, latin subset | SIL OFL 1.1 |
| ../fonts/atkinson-next-*.woff2 | Atkinson Hyperlegible Next 5.2.7 via @fontsource/atkinson-hyperlegible-next, latin subset | SIL OFL 1.1 |

To update: download the new versions to the same paths, then check the demo page (`index.html?demo`) renders code, tables and task lists.
