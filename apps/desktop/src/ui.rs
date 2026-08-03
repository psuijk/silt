//! View components: the projects list, a project's document tree, the update control
//! (last-updated + Update button + live status), and the new-source form.
use crate::api::{self, Project};
use crate::state::{Refresh, Updating};
use crate::tree::{build_tree, doc_count, FileRow, Folder};
use dioxus::prelude::*;
use std::collections::HashMap;

#[component]
pub fn ProjectsList(on_select: EventHandler<String>) -> Element {
    let mut refresh = use_context::<Refresh>();
    let mut show_form = use_signal(|| false);
    let projects = use_resource(move || {
        let _ = refresh(); // re-fetch when a run finishes
        async move { api::projects().await }
    });

    rsx! {
        div { class: "list-head",
            div { class: "section-label", "projects" }
            button { class: "btn-ghost", onclick: move |_| show_form.set(!show_form()), "+ New project" }
        }
        if show_form() {
            NewProjectForm {
                on_created: move |_| {
                    show_form.set(false);
                    refresh.set(refresh() + 1); // reflect the new project
                },
                on_cancel: move |_| show_form.set(false),
            }
        }
        match &*projects.read_unchecked() {
            None => rsx! { p { class: "muted", "Loading…" } },
            Some(Err(e)) => rsx! { StatusMsg { kind: "error", text: "{e}" } },
            Some(Ok(list)) if list.is_empty() => rsx! {
                StatusMsg { kind: "empty", text: "No projects registered yet." }
            },
            Some(Ok(list)) => rsx! {
                section { class: "list",
                    for p in list.iter() {
                        ProjectCard { key: "{p.id}", project: p.clone(), on_select }
                    }
                }
            },
        }
    }
}

#[component]
fn ProjectCard(project: Project, on_select: EventHandler<String>) -> Element {
    let id = project.id.clone();
    rsx! {
        div { class: "card", onclick: move |_| on_select.call(id.clone()),
            div { class: "card-main",
                div { class: "card-titleline",
                    span { class: "card-title", "{project.id}" }
                    ProjectStatus { id: project.id.clone(), updated_at: project.updated_at.clone() }
                }
                div { class: "card-sub mono", "{project.vault_path}" }
            }
            div { class: "card-right",
                UpdateButton { id: project.id.clone() }
                div { class: "chevron", "›" }
            }
        }
    }
}

#[component]
pub fn ProjectView(id: String, on_back: EventHandler<()>) -> Element {
    let mut refresh = use_context::<Refresh>();
    let mut show_form = use_signal(|| false);

    let did = id.clone();
    let detail = use_resource(move || {
        let _ = refresh();
        let did = did.clone();
        async move { api::project(did).await }
    });
    let aid = id.clone();
    let artifacts = use_resource(move || {
        let _ = refresh();
        let aid = aid.clone();
        async move { api::artifacts(aid).await }
    });

    let (updated_at, dests) = match &*detail.read_unchecked() {
        Some(Ok(d)) => (
            d.updated_at.clone(),
            d.sources.iter().map(|s| s.dest.clone()).collect::<Vec<_>>(),
        ),
        _ => (String::new(), vec![]),
    };

    rsx! {
        button { class: "back", onclick: move |_| on_back.call(()),
            span { class: "back-arrow", "←" }
            "projects"
        }
        div { class: "detail-head",
            div { class: "detail-titleline",
                h2 { class: "view-title", "{id}" }
                ProjectStatus { id: id.clone(), updated_at }
            }
            div { class: "detail-actions",
                button { class: "btn-ghost", onclick: move |_| show_form.set(!show_form()), "+ New source" }
                UpdateButton { id: id.clone() }
            }
        }

        if show_form() {
            NewSourceForm {
                id: id.clone(),
                on_created: move |_| {
                    show_form.set(false);
                    refresh.set(refresh() + 1); // reflect the new source
                },
                on_cancel: move |_| show_form.set(false),
            }
        }

        match &*artifacts.read_unchecked() {
            None => rsx! { p { class: "muted", "Loading…" } },
            Some(Err(e)) => rsx! { StatusMsg { kind: "error", text: "{e}" } },
            Some(Ok(list)) => {
                let root = build_tree(list, &dests);
                rsx! {
                    div { class: "section-label", "documents · {doc_count(&root)}" }
                    div { class: "tree",
                        for (name, child) in root.folders.iter() {
                            Folder { key: "{name}", name: name.clone(), node: child.clone() }
                        }
                        for f in root.files.iter() {
                            FileRow { key: "{f.name}", file: f.clone() }
                        }
                    }
                }
            }
        }
    }
}

// ProjectStatus is the inline status beside a project name: a live "updating" pill, or
// the last-updated date.
#[component]
fn ProjectStatus(id: String, updated_at: String) -> Element {
    let updating = use_context::<Updating>();
    let is_updating = updating.read().contains(&id);
    rsx! {
        if is_updating {
            span { class: "pill-updating", span { class: "spinner" } "updating" }
        } else if !updated_at.is_empty() {
            span { class: "status-inline", "updated {updated_at}" }
        } else {
            span { class: "status-inline muted", "never run" }
        }
    }
}

// UpdateButton triggers a run (disabled while one is in flight).
#[component]
fn UpdateButton(id: String) -> Element {
    let mut updating = use_context::<Updating>();
    let is_updating = updating.read().contains(&id);
    let pid = id.clone();
    rsx! {
        button {
            class: "btn-update",
            disabled: is_updating,
            onclick: move |evt| {
                evt.stop_propagation(); // don't navigate into the card
                let p = pid.clone();
                updating.write().insert(p.clone()); // optimistic: flip now
                spawn(async move { api::trigger_update(p).await });
            },
            "Update"
        }
    }
}

// NewProjectForm creates a project from an id + a vault directory. The vault is chosen
// with the native folder picker (so the path is guaranteed to exist), though it can be
// edited by hand. On success the list refreshes and the project appears.
#[component]
fn NewProjectForm(on_created: EventHandler<()>, on_cancel: EventHandler<()>) -> Element {
    let id = use_signal(String::new);
    let mut vault = use_signal(String::new);
    let mut error = use_signal(String::new);

    let create = move |_| {
        if id().trim().is_empty() || vault().trim().is_empty() {
            error.set("project id and vault folder are required".into());
            return;
        }
        let (i, v) = (id(), vault());
        let mut error = error;
        spawn(async move {
            match api::create_project(i, v).await {
                Ok(()) => on_created.call(()),
                Err(e) => error.set(e),
            }
        });
    };

    rsx! {
        div { class: "form",
            div { class: "form-title", "New project" }
            Field { label: "project id", placeholder: "enter a project name", value: id }
            div { class: "form-row",
                label { class: "form-label", "vault folder" }
                input {
                    class: "input",
                    placeholder: "/path/to/vault",
                    value: "{vault}",
                    oninput: move |e| vault.set(e.value()),
                }
                button {
                    class: "btn-ghost",
                    onclick: move |_| {
                        spawn(async move {
                            if let Some(h) = rfd::AsyncFileDialog::new().pick_folder().await {
                                vault.set(h.path().display().to_string());
                            }
                        });
                    },
                    "Choose…"
                }
            }
            if !error().is_empty() {
                div { class: "form-error", "{error}" }
            }
            div { class: "form-actions",
                button { class: "btn-ghost", onclick: move |_| on_cancel.call(()), "Cancel" }
                button { class: "btn-update", onclick: create, "Create" }
            }
        }
    }
}

#[component]
fn NewSourceForm(id: String, on_created: EventHandler<()>, on_cancel: EventHandler<()>) -> Element {
    let key = use_signal(String::new);
    let dest = use_signal(String::new);
    let mut typ = use_signal(|| "readai".to_string());
    let folder = use_signal(String::new); // readai
    let since = use_signal(String::new); // readai
    let doc_id = use_signal(String::new); // gdoc
    let glob = use_signal(String::new); // local
    let mut error = use_signal(String::new);

    let create = move |_| {
        if key().trim().is_empty() || dest().trim().is_empty() {
            error.set("key and vault folder are required".into());
            return;
        }
        // collect the connector-specific config from the fields shown for this type.
        let mut config = HashMap::new();
        let mut put = |k: &str, v: String| {
            if !v.trim().is_empty() {
                config.insert(k.to_string(), v);
            }
        };
        match typ().as_str() {
            "readai" => {
                put("folder", folder());
                put("since", since());
            }
            "gdoc" => put("doc_id", doc_id()),
            "local" => put("glob", glob()),
            _ => {}
        }
        let (i, k, d, t) = (id.clone(), key(), dest(), typ());
        let mut error = error;
        spawn(async move {
            match api::add_source(i, k, d, t, config).await {
                Ok(()) => on_created.call(()),
                Err(e) => error.set(e),
            }
        });
    };

    rsx! {
        div { class: "form",
            div { class: "form-title", "New source" }
            Field { label: "key", placeholder: "a name for this source", value: key }
            Field { label: "vault folder", placeholder: "transcripts", value: dest }
            div { class: "form-row",
                label { class: "form-label", "type" }
                select { class: "input", value: "{typ}", onchange: move |e| typ.set(e.value()),
                    option { value: "readai", "readai — Read.ai transcripts" }
                    option { value: "gdoc", "gdoc — Google Doc" }
                    option { value: "local", "local — files on disk" }
                }
            }
            match typ().as_str() {
                "gdoc" => rsx! { Field { label: "doc id", placeholder: "1AbC…", value: doc_id } },
                "local" => rsx! {
                    Field { label: "glob", placeholder: "inbox/*.md", value: glob }
                    PickRow { glob }
                },
                _ => rsx! {
                    Field { label: "Read.ai folder", placeholder: "optional — scope to one folder", value: folder }
                    Field { label: "since", placeholder: "optional — YYYY-MM-DD", value: since }
                },
            }
            if !error().is_empty() {
                div { class: "form-error", "{error}" }
            }
            div { class: "form-actions",
                button { class: "btn-ghost", onclick: move |_| on_cancel.call(()), "Cancel" }
                button { class: "btn-update", onclick: create, "Create" }
            }
        }
    }
}

#[component]
fn Field(label: String, placeholder: String, value: Signal<String>) -> Element {
    let mut value = value;
    rsx! {
        div { class: "form-row",
            label { class: "form-label", "{label}" }
            input {
                class: "input",
                placeholder,
                value: "{value}",
                oninput: move |e| value.set(e.value()),
            }
        }
    }
}

// PickRow offers native OS pickers for a local source, filling the glob field: a chosen
// file becomes an exact-match glob (its path); a chosen folder becomes "<folder>/*" (its
// direct files — Go's globber is non-recursive, and the connector skips subdirectories).
// The dialogs are async so they never block the UI event loop.
#[component]
fn PickRow(glob: Signal<String>) -> Element {
    let mut glob = glob;
    rsx! {
        div { class: "form-row",
            label { class: "form-label", "" }
            div { class: "pick-actions",
                button {
                    class: "btn-ghost",
                    onclick: move |_| {
                        spawn(async move {
                            if let Some(h) = rfd::AsyncFileDialog::new().pick_file().await {
                                glob.set(h.path().display().to_string());
                            }
                        });
                    },
                    "Choose file…"
                }
                button {
                    class: "btn-ghost",
                    onclick: move |_| {
                        spawn(async move {
                            if let Some(h) = rfd::AsyncFileDialog::new().pick_folder().await {
                                glob.set(format!("{}/*", h.path().display()));
                            }
                        });
                    },
                    "Choose folder…"
                }
            }
        }
    }
}

#[component]
fn StatusMsg(kind: String, text: String) -> Element {
    rsx! {
        div { class: "status status-{kind}", "{text}" }
    }
}
