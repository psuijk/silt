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

#[component]
pub fn Folder(name: String, node: TreeNode) -> Element {
    let mut open = use_signal(|| true);
    let count = doc_count(&node);

    rsx! {
        div { class: "folder-header", onclick: move |_| open.set(!open()),
            span { class: "caret", if open() { "▾" } else { "▸" } }
            span { class: "folder-name", "{name}" }
            span { class: "folder-count", "{count}" }
        }
        if open() {
            div { class: "folder-children",
                for (cname, child) in node.folders.iter() {
                    Folder { key: "{cname}", name: cname.clone(), node: child.clone() }
                }
                for f in node.files.iter() {
                    FileRow { key: "{f.name}", file: f.clone() }
                }
            }
        }
    }
}

#[component]
pub fn FileRow(file: FileLeaf) -> Element {
    rsx! {
        div { class: "file-row",
            span { class: "file-dot" }
            div { class: "file-main",
                div { class: "file-title", "{leaf_label(&file)}" }
                div { class: "file-name mono", "{file.name}" }
            }
            span { class: "file-date muted", "{file.date}" }
        }
    }
}
