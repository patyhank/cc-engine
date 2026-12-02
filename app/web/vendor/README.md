Optional third-party libraries, loaded lazily and only when present.

- mermaid.min.js: drop the minified mermaid build here to render mermaid
  diagrams (md.js and renderers/mermaid.html load it on demand). Without it
  the pages show the diagram source with a note, so everything works offline
  with no vendored code.

Markdown rendering is done by ../md.js (a small renderer that escapes all text
and checks URL schemes), so marked and DOMPurify are not needed.
