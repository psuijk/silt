//! The raw/ folder tree: model + recursive components. Built from indexed documents
//! plus each source's dest folder (so a source with no docs yet still shows its folder).
use crate::api::Artifact;
use dioxus::prelude::*;
use std::collections::BTreeMap;

#[derive(Clone, PartialEq, Default)]
pub struct TreeNode {
    pub folders: BTreeMap<String, TreeNode>, // sorted subfolders
    pub files: Vec<FileLeaf>,
}

#[derive(Clone, PartialEq)]
pub struct FileLeaf {
    pub name: String,
    pub title: String,
    pub date: String,
    pub kind: String,       // source connector type (gdoc, readai, …)
    pub source_key: String, // owning source (for per-source delete)
}

// is_single_doc reports whether a source type produces ONE document per source (so its
// type pill belongs on the file row) vs many (pill belongs on the containing folder).
pub fn is_single_doc(kind: &str) -> bool {
    kind == "gdoc"
}

// build_tree nests artifacts by their raw/ path (leading "raw/" stripped) and also
// ensures each dest folder exists, so newly-added (empty) sources show up.
pub fn build_tree(artifacts: &[Artifact], dests: &[String]) -> TreeNode {
    let mut root = TreeNode::default();
    for a in artifacts {
        let rel = a.path.strip_prefix("raw/").unwrap_or(&a.path);
        let parts: Vec<&str> = rel.split('/').filter(|s| !s.is_empty()).collect();
        if parts.is_empty() {
            continue;
        }
        let (dirs, file) = parts.split_at(parts.len() - 1);
        let mut node = &mut root;
        for d in dirs {
            node = node.folders.entry(d.to_string()).or_default();
        }
        node.files.push(FileLeaf {
            name: file[0].to_string(),
            title: a.title.clone(),
            date: a.date.clone(),
            kind: a.kind.clone(),
            source_key: a.source_key.clone(),
        });
    }
    for dest in dests {
        let mut node = &mut root;
        for seg in dest.split('/').filter(|s| !s.is_empty()) {
            node = node.folders.entry(seg.to_string()).or_default();
        }
    }
    root
}

pub fn doc_count(node: &TreeNode) -> usize {
    node.files.len() + node.folders.values().map(doc_count).sum::<usize>()
}

fn leaf_label(f: &FileLeaf) -> String {
    if f.title.is_empty() {
        f.name.clone()
    } else {
        f.title.clone()
    }
}

// Folder renders one folder. pill (a source type) and uninit are set only on a
// top-level source-dest folder — a multi-doc source's folder carries its type pill, and
// any never-synced source's folder carries an "uninitialized" pill. Nested folders pass
// pill: None / uninit: false.
// delete_key: set on a many-doc source's folder — its ✕ removes that source.
// on_delete_source: raised with a source key when a ✕ is clicked (the parent confirms).
#[component]
pub fn Folder(
    name: String,
    node: TreeNode,
    pill: Option<String>,
    uninit: bool,
    delete_key: Option<String>,
    on_delete_source: EventHandler<String>,
) -> Element {
    let mut open = use_signal(|| true);
    let count = doc_count(&node);

    // The header + all nested children, rendered once; a source-owned folder then wraps
    // this whole block in a soft gray backing (below).
    let inner = rsx! {
        div { class: "folder-header", onclick: move |_| open.set(!open()),
            span { class: "caret", if open() { "▾" } else { "▸" } }
            span { class: "folder-name", "{name}" }
            span { class: "folder-count", "{count}" }
            if let Some(p) = pill.clone() {
                span { class: "src-pill src-pill-{p}", "{p}" }
            }
            if uninit {
                span { class: "pill-uninit", "uninitialized" }
            }
            if let Some(k) = delete_key.clone() {
                button {
                    class: "icon-x",
                    onclick: move |evt: Event<MouseData>| {
                        evt.stop_propagation();
                        on_delete_source.call(k.clone());
                    },
                    "✕"
                }
            }
        }
        if open() {
            div { class: "folder-children",
                for (cname, child) in node.folders.iter() {
                    Folder { key: "{cname}", name: cname.clone(), node: child.clone(), pill: None, uninit: false, delete_key: None, on_delete_source }
                }
                for f in node.files.iter() {
                    FileRow { key: "{f.name}", file: f.clone(), on_delete_source }
                }
            }
        }
    };

    // A many-doc source owns the whole folder: while EXPANDED, give the whole block a
    // soft gray backing so the header + every document under it read as one source. When
    // collapsed it's just a normal folder row (with the usual hover).
    if pill.is_some() && open() {
        rsx! { div { class: "src-box", {inner} } }
    } else {
        inner
    }
}

#[component]
pub fn FileRow(file: FileLeaf, on_delete_source: EventHandler<String>) -> Element {
    // A single-doc source (gdoc) IS this file, so its ✕ deletes the source.
    let deletable = is_single_doc(&file.kind) && !file.source_key.is_empty();
    rsx! {
        div { class: "file-row",
            span { class: "file-dot" }
            div { class: "file-main",
                div { class: "file-title", "{leaf_label(&file)}" }
                div { class: "file-name mono", "{file.name}" }
            }
            // Right column: a single-doc source (gdoc) shows its type pill stacked above
            // the date; many-doc sources show the pill on the folder instead.
            div { class: "file-right",
                if is_single_doc(&file.kind) {
                    span { class: "src-pill src-pill-{file.kind}", "{file.kind}" }
                }
                span { class: "file-date muted", "{file.date}" }
            }
            if deletable {
                button {
                    class: "icon-x",
                    onclick: {
                        let k = file.source_key.clone();
                        move |evt: Event<MouseData>| {
                            evt.stop_propagation();
                            on_delete_source.call(k.clone());
                        }
                    },
                    "✕"
                }
            }
        }
    }
}
