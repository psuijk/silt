//! The app stylesheet, injected once by App via a <style> element.
pub const CSS: &str = r#"
:root {
  --bg: #0d0f13;
  --surface: #16191f;
  --surface-hover: #1b1f27;
  --border: #262b34;
  --border-hover: #3a4152;
  --text: #e8eaed;
  --muted: #9aa0aa;
  --faint: #6b7280;
  --accent: #8b7cf6;
  --accent-soft: rgba(139, 124, 246, 0.14);
  --danger: #f47174;
  --mono: ui-monospace, "SF Mono", Menlo, monospace;
}
* { box-sizing: border-box; }
html, body {
  margin: 0;
  background: var(--bg);
  color: var(--text);
  font-family: -apple-system, system-ui, "Segoe UI", sans-serif;
  font-size: 14px;
  -webkit-font-smoothing: antialiased;
  color-scheme: dark; /* native controls (select popup, scrollbars) render dark */
}
.mono { font-family: var(--mono); }
.muted { color: var(--muted); }

/* zoom scales the whole UI up slightly (keeps every proportion; px-based layout) */
.app { max-width: 680px; margin: 0 auto; padding: 0 24px 64px; zoom: 1.15; }

/* the header is the window drag handle (no native titlebar); its padding-top gives a
   generous grab band that also clears the floating traffic-light buttons */
.brand { display: flex; align-items: baseline; justify-content: space-between; padding-top: 46px; margin-bottom: 28px; }
.brand-left { display: flex; align-items: baseline; gap: 10px; cursor: pointer; }
.wordmark {
  font-size: 24px; font-weight: 700; letter-spacing: -0.02em;
  background: linear-gradient(120deg, #b6a9ff, #8b7cf6);
  -webkit-background-clip: text; background-clip: text; color: transparent;
}
.tagline { color: var(--faint); font-size: 12.5px; letter-spacing: 0.02em; }
.nav-link {
  background: none; border: 1px solid transparent; color: var(--muted); cursor: pointer;
  font-size: 13px; font-weight: 500; padding: 5px 10px; border-radius: 7px; transition: all 0.14s;
}
.nav-link:hover { color: var(--text); background: var(--surface); border-color: var(--border); }
.pill-ok { color: var(--accent); font-size: 12.5px; font-weight: 600; white-space: nowrap; }
.authlink { margin-top: 10px; }
.authlink-toggle { background: none; border: none; color: var(--muted); font-size: 12px; cursor: pointer; padding: 0; }
.authlink-toggle:hover { color: var(--text); }
.authlink-hint { color: var(--muted); font-size: 12px; margin: 6px 0 5px; }
.authlink-row { display: flex; align-items: flex-start; gap: 8px; }
.authlink-url {
  flex: 1; font-size: 11.5px; color: var(--accent); background: var(--bg);
  border: 1px solid var(--border); border-radius: 7px; padding: 8px 10px;
  user-select: all; word-break: break-all; line-height: 1.5;
}
.authlink-copy { flex-shrink: 0; align-self: flex-start; }

.list-head { display: flex; align-items: center; justify-content: space-between; margin-bottom: 12px; }
.list-head .section-label { margin-bottom: 0; }
.list-head-actions { display: flex; align-items: center; gap: 8px; }
.list { display: flex; flex-direction: column; gap: 8px; }

/* project card — single row (Update button vertically centered); name + last-updated
   inline on the left, full path below */
.card {
  display: flex; align-items: center; justify-content: space-between; gap: 14px;
  padding: 15px 16px; background: var(--surface);
  border: 1px solid var(--border); border-radius: 11px;
  cursor: pointer; transition: all 0.14s ease;
}
.card:hover { background: var(--surface-hover); border-color: var(--border-hover); transform: translateY(-1px); }
.card-main { flex: 1; min-width: 0; }
.card-titleline { display: flex; align-items: baseline; gap: 10px; }
.card-title { font-weight: 600; font-size: 15px; }
.status-inline { color: var(--muted); font-size: 12px; white-space: nowrap; }
.card-sub { color: var(--muted); font-size: 12px; margin-top: 3px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.card-right { display: flex; align-items: center; gap: 12px; flex-shrink: 0; }
.chevron { color: var(--faint); font-size: 20px; line-height: 1; }

/* back link */
.back {
  display: inline-flex; align-items: center; gap: 7px;
  background: none; border: 1px solid transparent; color: var(--muted); cursor: pointer;
  font-size: 13px; padding: 6px 11px; margin: 0 0 16px -11px; border-radius: 8px;
  transition: all 0.14s;
}
.back:hover { color: var(--text); background: var(--surface); border-color: var(--border); }
.back-arrow { font-size: 15px; line-height: 1; }

.detail-head { display: flex; align-items: center; justify-content: space-between; gap: 16px; margin: 2px 0 24px; }
.detail-titleline { display: flex; align-items: baseline; gap: 12px; }
.detail-actions { display: flex; align-items: center; gap: 10px; flex-shrink: 0; }
.wire-status { color: var(--muted); font-size: 12.5px; margin: -14px 0 18px; }
.view-title { font-size: 21px; font-weight: 650; margin: 0; letter-spacing: -0.01em; }
.section-label {
  text-transform: uppercase; letter-spacing: 0.08em; font-size: 11px;
  font-weight: 600; color: var(--faint); margin-bottom: 12px;
}

/* update control */
.update-control { display: flex; align-items: center; gap: 12px; }
.last-updated { color: var(--muted); font-size: 12px; white-space: nowrap; }
.btn-update {
  background: var(--accent-soft); color: var(--accent); border: 1px solid transparent;
  font-size: 12.5px; font-weight: 600; padding: 6px 14px; border-radius: 8px; cursor: pointer;
  transition: all 0.14s; white-space: nowrap;
}
.btn-update:hover:not(:disabled) { background: var(--accent); color: #fff; }
.btn-update:disabled { opacity: 0.45; cursor: default; }
.pill-updating { display: inline-flex; align-items: center; gap: 7px; color: var(--accent); font-size: 12px; font-weight: 600; white-space: nowrap; }
.spinner {
  width: 11px; height: 11px; border: 2px solid var(--accent-soft);
  border-top-color: var(--accent); border-radius: 50%;
  display: inline-block; animation: spin 0.7s linear infinite;
}
@keyframes spin { to { transform: rotate(360deg); } }

/* folder tree */
.tree { display: flex; flex-direction: column; gap: 1px; }
.folder-header {
  display: flex; align-items: center; gap: 8px; padding: 7px 9px;
  border-radius: 7px; cursor: pointer; user-select: none; transition: background 0.12s;
}
.folder-header:hover { background: var(--surface); }
.caret { color: var(--faint); font-size: 10px; width: 10px; text-align: center; }
.folder-name { font-weight: 600; font-size: 13.5px; }
.folder-count { color: var(--faint); font-size: 11px; background: var(--surface); padding: 1px 8px; border-radius: 10px; margin-left: 2px; }
.folder-children { margin-left: 14px; padding-left: 8px; border-left: 1px solid var(--border); display: flex; flex-direction: column; gap: 1px; }
.file-row { display: flex; align-items: center; gap: 10px; padding: 6px 9px; border-radius: 7px; transition: background 0.12s; }
.file-row:hover { background: var(--surface); }
.file-dot { width: 5px; height: 5px; border-radius: 50%; background: var(--accent); opacity: 0.55; flex-shrink: 0; }
.file-main { flex: 1; min-width: 0; }
.file-title { font-size: 13px; }
.file-name { color: var(--faint); font-size: 11px; margin-top: 2px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.file-date { font-size: 11.5px; flex-shrink: 0; }

/* new-source form (opened from the header "+ New source") */
.form {
  margin: 0 0 22px; background: var(--surface); border: 1px solid var(--border);
  border-radius: 11px; padding: 18px;
}
.form-title { font-weight: 650; font-size: 15px; margin-bottom: 14px; }
.form-row { display: flex; align-items: center; gap: 12px; margin-bottom: 10px; }
.form-label { width: 116px; flex-shrink: 0; color: var(--muted); font-size: 12.5px; }
.input {
  flex: 1; background: var(--bg); border: 1px solid var(--border); color: var(--text);
  font-size: 13px; padding: 8px 11px; border-radius: 7px; outline: none; transition: border-color 0.14s;
}
.input::placeholder { color: var(--faint); }
.input:focus { border-color: var(--accent); }
select.input {
  cursor: pointer;
  -webkit-appearance: none; appearance: none;
  padding-right: 32px;
  background-image: url('data:image/svg+xml;utf8,<svg xmlns="http://www.w3.org/2000/svg" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="%239aa0aa" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="6 9 12 15 18 9"/></svg>');
  background-repeat: no-repeat;
  background-position: right 11px center;
}
.pick-actions { display: flex; gap: 8px; }
.form-error { color: var(--danger); font-size: 12.5px; margin: 4px 0 10px; }
.form-actions { display: flex; justify-content: flex-end; gap: 10px; margin-top: 14px; }
.btn-ghost {
  background: none; border: 1px solid var(--border); color: var(--muted);
  font-size: 12.5px; font-weight: 600; padding: 6px 14px; border-radius: 8px; cursor: pointer; transition: all 0.14s;
}
.btn-ghost:hover { color: var(--text); border-color: var(--border-hover); }
.btn-danger {
  background: rgba(244, 113, 116, 0.14); color: var(--danger); border: 1px solid transparent;
  font-size: 12.5px; font-weight: 600; padding: 6px 14px; border-radius: 8px; cursor: pointer; transition: all 0.14s;
}
.btn-danger:hover { background: var(--danger); color: #fff; }

/* ✕ delete affordance: hidden until its row/card is hovered */
.icon-x {
  background: none; border: none; color: var(--faint); cursor: pointer; font-size: 12px;
  padding: 2px 6px; border-radius: 6px; opacity: 0; transition: opacity 0.12s, color 0.12s; flex-shrink: 0;
}
.card:hover .icon-x, .folder-header:hover .icon-x, .file-row:hover .icon-x { opacity: 0.65; }
.icon-x:hover { opacity: 1; color: var(--danger); background: rgba(244, 113, 116, 0.12); }

/* confirmation modal */
.confirm-modal { max-width: 400px; padding: 20px; }
.confirm-msg { font-size: 13.5px; line-height: 1.5; color: var(--text); margin-bottom: 18px; }
.confirm-actions { display: flex; justify-content: flex-end; gap: 10px; }

/* source-type pill in the doc tree (folder for many-doc sources, file for single-doc) +
   the "uninitialized" marker on a never-synced source's folder */
.src-pill { font-size: 10.5px; font-weight: 600; color: var(--faint); background: var(--surface); padding: 1px 8px; border-radius: 6px; flex-shrink: 0; }
/* source-type pill colors: gdoc blue, readai purple, local green */
.src-pill-gdoc { color: #6ea8fe; background: rgba(110, 168, 254, 0.15); }
.src-pill-readai { color: #b6a9ff; background: rgba(139, 124, 246, 0.17); }
.src-pill-local { color: #63d29b; background: rgba(99, 210, 155, 0.15); }
.pill-uninit { color: #e0a63a; background: rgba(224, 166, 58, 0.13); font-size: 10.5px; font-weight: 600; padding: 1px 8px; border-radius: 10px; white-space: nowrap; flex-shrink: 0; }
/* folder pills right-align (line up with the file pills down the right edge) */
.folder-header .src-pill, .folder-header .pill-uninit { margin-left: auto; }
.folder-header .src-pill ~ .pill-uninit { margin-left: 0; }
/* a source-owned folder gets a soft gray backing over the whole block (header + every
   document under it) — the hover shade, extended to cover the entire source */
.src-box { background: var(--surface); border-radius: 10px; padding: 3px; margin: 4px 0; }
.src-box > .folder-children { border-left-color: transparent; }
/* hovering the source's top row highlights the WHOLE backed group (not just its bar) —
   signalling you're hovering the entire source; inner rows still highlight individually */
.src-box:has(> .folder-header:hover) { background: var(--surface-hover); }
.src-box > .folder-header:hover { background: transparent; }
.src-box .folder-children .folder-header:hover, .src-box .file-row:hover { background: var(--surface-hover); }
/* file row: pill stacked above the date, right-aligned */
.file-right { display: flex; flex-direction: column; align-items: flex-end; gap: 3px; flex-shrink: 0; }

/* payload modal */
.modal-overlay { position: fixed; inset: 0; background: rgba(0, 0, 0, 0.55); display: flex; align-items: center; justify-content: center; padding: 40px; z-index: 50; }
.modal { background: var(--surface); border: 1px solid var(--border); border-radius: 12px; width: 100%; max-width: 720px; max-height: 80vh; display: flex; flex-direction: column; overflow: hidden; }
.modal-head { display: flex; align-items: center; justify-content: space-between; padding: 14px 16px; border-bottom: 1px solid var(--border); }
.modal-head-actions { display: flex; align-items: center; gap: 8px; }
.modal-title { font-weight: 650; font-size: 14px; }
.modal-close { background: none; border: none; color: var(--muted); font-size: 15px; cursor: pointer; padding: 2px 6px; border-radius: 6px; }
.modal-close:hover { color: var(--text); background: var(--bg); }
.modal-payload { margin: 0; padding: 16px; overflow: auto; font-size: 12px; line-height: 1.6; color: var(--text); white-space: pre-wrap; word-break: break-word; }

/* last-run log (per-source outcome + errors) */
.runlog { display: flex; flex-direction: column; gap: 4px; margin-bottom: 22px; }
.runrow { display: flex; align-items: flex-start; gap: 10px; padding: 7px 9px; background: var(--surface); border-radius: 8px; }
.run-dot { width: 6px; height: 6px; border-radius: 50%; margin-top: 6px; flex-shrink: 0; }
.run-dot.ok { background: #4ade80; }
.run-dot.err { background: var(--danger); }
.run-err { color: var(--danger); font-size: 12px; margin-top: 3px; font-family: var(--mono); word-break: break-word; }

.status { padding: 18px; border-radius: 10px; font-size: 13px; text-align: center; }
.status-empty { color: var(--muted); border: 1px dashed var(--border); }
.status-error { color: var(--danger); background: rgba(244, 113, 116, 0.08); }
"#;
