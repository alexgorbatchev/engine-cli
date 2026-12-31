pub(crate) mod install;
pub(crate) mod releases;
pub(crate) mod remote;
pub(crate) mod service;

use ely_core::{
    Assets,
    buttons::{Button, ButtonVariant},
    forms::{Checkbox, Choice, Input, InputEvent, RadioGroup, TextInput},
    overlays::Dialog,
    primitives::{FocusScope, Icon, IconName, Tooltip},
    theme::{ActiveTheme, Mode, Palette, Theme},
};
use gpui::{
    App, Bounds, ClipboardItem, Context, Entity, FocusHandle, Image, ImageFormat, KeyBinding, Menu,
    MenuItem, PathPromptOptions, Pixels, Window, WindowAppearance, WindowBounds, WindowOptions,
    div, img, prelude::*, px, rgb, size,
};
use releases::{Appearance, Release, Settings};
use semver::Version;
use std::{
    borrow::Cow,
    cell::Cell,
    path::{Path, PathBuf},
    rc::Rc,
    sync::{Arc, LazyLock, Mutex, PoisonError},
    time::{Duration, Instant, SystemTime, UNIX_EPOCH},
};

static APP_ICON: LazyLock<Arc<Image>> = LazyLock::new(|| {
    Arc::new(Image::from_bytes(
        ImageFormat::Png,
        include_bytes!("../assets/EngineCompanion.png").to_vec(),
    ))
});

const VERSION: &str = env!("CARGO_PKG_VERSION");
fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs()
}

/// Matches how long Engine CLI honors an unused code.
const CODE_LIFETIME: Duration = Duration::from_secs(5 * 60);

struct PairingPrompt {
    code: String,
    browser_url: String,
    allow_edits: bool,
    issued: Instant,
    copied: Option<Copied>,
}

struct AddressCheck {
    origin: String,
    message: Option<String>,
}

#[derive(Clone, Copy, PartialEq)]
enum Copied {
    Code,
    Link,
}

type SharedService = Arc<Mutex<service::Service>>;

fn access_label(allow_edits: bool, allow_fetch: bool) -> &'static str {
    match (allow_edits, allow_fetch) {
        (true, true) => "Play, rate and fetch mixes",
        (true, false) => "Browse, play and rate tracks",
        _ => "Browse and play only",
    }
}

struct Desktop {
    focus: FocusHandle,
    path: PathBuf,
    settings: Settings,
    local: Version,
    dependency: Result<String, String>,
    release_note: String,
    update_fallback: bool,
    connection: String,
    checking: bool,
    starting: bool,
    service: Option<SharedService>,
    address_check: Option<AddressCheck>,
    browsers: Vec<service::Browser>,
    browser_labels: Vec<(String, String)>,
    allow_edits: bool,
    inviting: bool,
    pairing: Option<PairingPrompt>,
    pairing_open: bool,
    fitted_height: Rc<Cell<Option<Pixels>>>,
    restart: Option<service::Restart>,
    installing: bool,
    hosted_address: Entity<TextInput>,
    library: Option<PathBuf>,
    remote: remote::Panel,
}

fn saved_note(library: Option<&Path>) -> String {
    let saved = "Connection settings saved.";
    library
        .and_then(service::library_problem)
        .map_or_else(|| saved.into(), |problem| format!("{saved} {problem}"))
}

fn hosted_origin(value: &str) -> Option<String> {
    let url = url::Url::parse(value.trim()).ok()?;
    (url.scheme() == "https"
        && url.host().is_some()
        && url.username().is_empty()
        && url.password().is_none()
        && url.path() == "/"
        && url.query().is_none()
        && url.fragment().is_none())
    .then(|| url.origin().ascii_serialization())
}

fn check_web_app(origin: &str) -> String {
    let agent: ureq::Agent = ureq::Agent::config_builder()
        .timeout_global(Some(Duration::from_secs(5)))
        .max_redirects(0)
        .http_status_as_error(false)
        .build()
        .into();
    match agent.head(origin).call() {
        Ok(response) if response.status().is_success() => "The web app address responded.".into(),
        Ok(response) => format!(
            "The web app address returned HTTP {}.",
            response.status().as_u16()
        ),
        Err(ureq::Error::Timeout(_)) => "The web app address took too long to respond.".into(),
        Err(_) => "Could not reach the web app address.".into(),
    }
}

impl Desktop {
    fn choose_library(&mut self, cx: &mut Context<Self>) {
        let picker = cx.prompt_for_paths(PathPromptOptions {
            files: false,
            directories: true,
            multiple: false,
            prompt: Some("Choose your Engine library folder".into()),
        });
        cx.spawn(async move |this, cx| {
            let selection = picker.await;
            let _ = this.update(cx, |app, cx| {
                match selection {
                    Ok(Ok(Some(folders))) => {
                        app.library = folders.into_iter().next();
                        app.connection = app
                            .library
                            .as_deref()
                            .and_then(service::library_problem)
                            .unwrap_or_default()
                            .into();
                    }
                    Ok(Ok(None)) => {}
                    _ => app.connection = "Could not open the folder picker.".into(),
                }
                cx.notify();
            });
        })
        .detach();
    }

    fn save_connection(&mut self, cx: &mut Context<Self>) -> bool {
        let Some(origin) = hosted_origin(self.hosted_address.read(cx).text()) else {
            self.connection = "Enter the web app address, starting with https://.".into();
            cx.notify();
            return false;
        };
        let Some(library) = self.library.clone() else {
            self.connection = "Choose your Engine library folder.".into();
            cx.notify();
            return false;
        };
        let changed = self
            .settings
            .origin
            .as_ref()
            .is_some_and(|saved| saved != &origin)
            || self
                .settings
                .library
                .as_ref()
                .is_some_and(|saved| saved != &library);
        let previous_origin = self.settings.origin.replace(origin);
        let previous_library = self.settings.library.replace(library);
        if let Err(error) = self.settings.save(&self.path) {
            self.settings.origin = previous_origin;
            self.settings.library = previous_library;
            self.connection = format!("Could not save connection settings: {error}");
            cx.notify();
            return false;
        }
        if changed {
            self.restart = None;
            self.remote.stop();
        }
        if self.remote.selected.is_none() {
            self.remote_request(serde_json::json!({"action": "status"}), cx);
        }
        true
    }

    fn required(&self) -> bool {
        self.settings
            .release
            .as_ref()
            .and_then(Release::versions_for_host)
            .is_some_and(|(_, minimum)| &self.local < minimum)
    }

    fn save(&mut self) {
        if let Err(e) = self.settings.save(&self.path) {
            self.release_note = format!("Could not save update settings: {e}");
        }
    }

    fn set_appearance(&mut self, appearance: Appearance, cx: &mut Context<Self>) {
        let previous = std::mem::replace(&mut self.settings.appearance, appearance);
        if let Err(error) = self.settings.save(&self.path) {
            self.settings.appearance = previous;
            self.release_note = format!("Could not save theme: {error}");
            cx.notify();
            return;
        }
        apply_appearance(appearance, cx);
        cx.notify();
    }

    fn check_updates(&mut self, cx: &mut Context<Self>) {
        if self.checking || self.installing || self.starting {
            return;
        }
        self.checking = true;
        self.release_note.clear();
        self.update_fallback = false;
        self.settings.checked = Some(now());
        self.save();
        let probe = cx.background_executor().spawn(async { service::check() });
        let fetch = cx.background_executor().spawn(async { Release::fetch() });
        cx.spawn(async move |this, cx| {
            let dependency = probe.await;
            let _ = this.update(cx, |app, cx| {
                app.dependency = dependency;
                cx.notify();
            });
            let result = fetch.await;
            let _ = this.update(cx, |app, cx| {
                app.checking = false;
                let fetched = if let Ok(release) = result {
                    app.settings.release = Some(release);
                    app.save();
                    true
                } else {
                    false
                };
                if app.required() {
                    app.browsers.clear();
                    if let Some(service) = app.service.take() {
                        match stop_for_update(&service) {
                            Ok(state) => app.restart = Some(state),
                            Err(error) => {
                                app.release_note = error;
                                cx.notify();
                                return;
                            }
                        }
                    }
                    app.pairing = None;
                    app.pairing_open = false;
                    app.connection.clear();
                }
                if let Some(release) = app
                    .settings
                    .release
                    .as_ref()
                    .filter(|release| {
                        release.versions_for_host().is_some_and(|(latest, _)| {
                            update_needed(&app.local, latest, app.dependency.is_ok())
                        })
                    })
                    .cloned()
                {
                    app.install_update(release, cx);
                } else if !fetched {
                    app.release_note = "Could not check for updates. Try again later.".into();
                    app.update_fallback = app.dependency.is_err();
                } else if app.dependency.is_err() {
                    app.release_note = "Install the latest companion package to connect.".into();
                    app.update_fallback = true;
                } else if app.release_note.is_empty() {
                    app.release_note = "You’re up to date.".into();
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn checking_address(&self) -> bool {
        self.address_check
            .as_ref()
            .is_some_and(|check| check.message.is_none())
    }

    fn test_connection(&mut self, cx: &mut Context<Self>) {
        if self.checking_address() {
            return;
        }
        let Some(origin) = hosted_origin(self.hosted_address.read(cx).text()) else {
            return;
        };
        self.address_check = Some(AddressCheck {
            origin: origin.clone(),
            message: None,
        });
        let work = cx
            .background_executor()
            .spawn(async move { check_web_app(&origin) });
        cx.spawn(async move |this, cx| {
            let message = work.await;
            let _ = this.update(cx, |app, cx| {
                if let Some(check) = &mut app.address_check {
                    check.message = Some(message);
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn connect(&mut self, cx: &mut Context<Self>) {
        if self.service.is_some() {
            self.end_connection("");
            cx.notify();
            return;
        }
        if self.checking
            || self.installing
            || self.starting
            || self.required()
            || self.dependency.is_err()
        {
            return;
        }
        if !self.save_connection(cx) {
            return;
        }
        let (Some(origin), Some(library)) =
            (self.settings.origin.clone(), self.settings.library.clone())
        else {
            return;
        };
        self.starting = true;
        let restart = self.restart.take();
        let allow_edits = self.allow_edits;
        let work = cx.background_executor().spawn(async move {
            let result = service::start(&origin, &library, allow_edits, restart.as_ref());
            (result, restart)
        });
        cx.spawn(async move |this, cx| {
            let (result, restart) = work.await;
            let _ = this.update(cx, |app, cx| {
                app.starting = false;
                if app.required() {
                    app.restart = restart;
                } else {
                    match result {
                        Ok((service, invitation)) => {
                            app.service = Some(Arc::new(Mutex::new(service)));
                            if let Some(invitation) = invitation {
                                app.show_invitation(invitation, allow_edits);
                            } else {
                                app.connection = "Browser connection restored.".into();
                            }
                            app.watch_browsers(cx);
                        }
                        Err(message) => {
                            app.restart = restart;
                            app.connection = message;
                            app.dependency = service::check();
                        }
                    }
                }
                if app.settings.due(now()) {
                    app.check_updates(cx);
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn end_connection(&mut self, message: impl Into<String>) {
        self.service = None;
        self.inviting = false;
        self.browsers.clear();
        self.pairing = None;
        self.pairing_open = false;
        self.connection = message.into();
    }

    fn show_invitation(&mut self, invitation: service::Invitation, allow_edits: bool) {
        self.pairing = Some(PairingPrompt {
            code: invitation.code,
            browser_url: invitation.browser_url,
            allow_edits,
            issued: Instant::now(),
            copied: None,
        });
        self.pairing_open = true;
        self.connection.clear();
    }

    /// Runs a request to the local service off the UI thread. The reply is
    /// dropped when the connection it belongs to has ended.
    fn ask<T: Send + 'static>(
        &self,
        request: impl FnOnce(&mut service::Service) -> Result<T, String> + Send + 'static,
        reply: impl FnOnce(&mut Self, Result<T, String>, &mut Context<Self>) + 'static,
        cx: &mut Context<Self>,
    ) {
        let Some(service) = self.service.clone() else {
            return;
        };
        let work = cx.background_executor().spawn(async move {
            let result = request(&mut service.lock().unwrap_or_else(PoisonError::into_inner));
            (service, result)
        });
        cx.spawn(async move |this, cx| {
            let (service, result) = work.await;
            let _ = this.update(cx, |app, cx| {
                if app.connected_to(&service) {
                    reply(app, result, cx);
                    cx.notify();
                }
            });
        })
        .detach();
    }

    fn connected_to(&self, service: &SharedService) -> bool {
        self.service
            .as_ref()
            .is_some_and(|current| Arc::ptr_eq(current, service))
    }

    fn watch_browsers(&self, cx: &mut Context<Self>) {
        let Some(service) = self.service.clone() else {
            return;
        };
        let service = Arc::downgrade(&service);
        cx.spawn(async move |this, cx| {
            loop {
                let Some(current) = service.upgrade() else {
                    break;
                };
                let result = cx
                    .background_executor()
                    .spawn(async move {
                        let result = current
                            .lock()
                            .unwrap_or_else(PoisonError::into_inner)
                            .browsers();
                        (current, result)
                    })
                    .await;
                let watching = this.update(cx, |app, cx| {
                    let (current, result) = result;
                    if !app.connected_to(&current) {
                        return false;
                    }
                    match result {
                        Ok(browsers) => app.show_browsers(browsers, cx),
                        Err(message) => {
                            app.end_connection(message);
                            cx.notify();
                        }
                    }
                    app.service.is_some()
                });
                if !matches!(watching, Ok(true)) {
                    break;
                }
                cx.background_executor().timer(Duration::from_secs(1)).await;
            }
        })
        .detach();
    }

    fn show_browsers(&mut self, browsers: Vec<service::Browser>, cx: &mut Context<Self>) {
        let approved = newly_approved(&self.browsers, &browsers).map(|b| b.name().to_owned());
        if self.pairing.is_some()
            && let Some(name) = approved
        {
            // The code works once, so it has nothing left to offer.
            self.pairing = None;
            self.pairing_open = false;
            self.connection = format!("{name} is now approved.");
            cx.notify();
        } else if self
            .pairing
            .as_ref()
            .is_some_and(|prompt| prompt.issued.elapsed() >= CODE_LIFETIME)
        {
            self.pairing = None;
            self.pairing_open = false;
            self.connection = "The pairing code expired.".into();
            cx.notify();
        }
        let now = chrono::Utc::now();
        let labels = |browsers: &[service::Browser]| -> Vec<_> {
            browsers
                .iter()
                .map(|browser| (browser.id.clone(), browser.time_left(now)))
                .collect()
        };
        if self.browser_labels != labels(&browsers) {
            self.browser_labels = labels(&browsers);
            cx.notify();
        }
        self.browsers = browsers;
    }

    fn invite(&mut self, cx: &mut Context<Self>) {
        if self.inviting {
            return;
        }
        self.inviting = true;
        let allow_edits = self.allow_edits;
        self.ask(
            move |service| service.invite(allow_edits),
            move |app, result, _| {
                app.inviting = false;
                match result {
                    Ok(invitation) => app.show_invitation(invitation, allow_edits),
                    Err(message) => app.connection = message,
                }
            },
            cx,
        );
        cx.notify();
    }

    fn revoke(&mut self, id: String, name: String, cx: &mut Context<Self>) {
        self.ask(
            move |service| service.revoke(&id),
            move |app, result, cx| match result {
                Ok(browsers) => {
                    app.show_browsers(browsers, cx);
                    app.connection = format!("{name} no longer has access.");
                }
                Err(message) => app.end_connection(message),
            },
            cx,
        );
    }

    fn browsers_section(
        &self,
        colors: &Palette,
        can_edit: bool,
        cx: &mut Context<Self>,
    ) -> gpui::Div {
        let mut section = section(colors, IconName::Globe, "Browsers");
        let connected = self.service.is_some();
        if connected && !self.connection.is_empty() {
            section = section.child(self.status(colors));
        } else if connected && self.browsers.is_empty() {
            section = section.child(
                div()
                    .text_color(colors.fg_muted)
                    .child("No browser has access."),
            );
        }
        for (index, browser) in self.browsers.iter().enumerate().filter(|_| connected) {
            let (id, name) = (browser.id.clone(), browser.name().to_owned());
            let detail = format!(
                "{} · {}",
                access_label(browser.allow_edits, browser.allow_fetch),
                browser.time_left(chrono::Utc::now())
            );
            section = section.child(
                div()
                    .flex()
                    .items_center()
                    .gap_2()
                    .child(
                        div()
                            .flex_1()
                            .min_w_0()
                            .child(name.clone())
                            .child(div().text_color(colors.fg_muted).child(detail)),
                    )
                    .child(
                        Button::new(("revoke", index), "Remove access")
                            .name(format!("Remove access for {name}"))
                            .on_click(cx.listener(move |app, _, _, cx| {
                                app.revoke(id.clone(), name.clone(), cx);
                            })),
                    ),
            );
        }
        let choosing = self.pairing.is_none();
        if choosing {
            section = section.child(
                div()
                    .flex()
                    .flex_col()
                    .gap_2()
                    .when(connected && !self.browsers.is_empty(), |choice| {
                        choice
                            .mt_1()
                            .pt_4()
                            .border_t_1()
                            .border_color(colors.border)
                    })
                    .child("The next browser you pair can")
                    .child(
                        RadioGroup::new(
                            "access",
                            [
                                Choice::new("read", access_label(false, false)),
                                Choice::new("edit", access_label(true, true)),
                            ],
                        )
                        .selected(if self.allow_edits { "edit" } else { "read" })
                        .on_change(cx.listener(
                            |app, selected: &gpui::SharedString, _, cx| {
                                app.allow_edits = selected.as_ref() == "edit";
                                cx.notify();
                            },
                        )),
                    ),
            );
        }
        let ready = self.library.is_some()
            && hosted_origin(self.hosted_address.read(cx).text()).is_some()
            && !self.required()
            && self.dependency.is_ok();
        section.child(
            div()
                .flex()
                .flex_wrap()
                .items_center()
                .gap_2()
                .when(choosing, |actions| {
                    actions.child(
                        Button::new(
                            "pair",
                            if self.browsers.is_empty() {
                                "Pair a browser"
                            } else {
                                "Pair another browser"
                            },
                        )
                        .icon(IconName::Shield)
                        .primary()
                        .disabled(if connected {
                            self.inviting
                        } else {
                            !ready || !can_edit || self.checking
                        })
                        .on_click(cx.listener(|app, _, _, cx| {
                            if app.service.is_some() {
                                app.invite(cx);
                            } else {
                                app.connect(cx);
                            }
                        })),
                    )
                })
                .when(connected && self.pairing.is_some(), |actions| {
                    actions.child(self.show_code_button(cx))
                }),
        )
    }

    fn status(&self, colors: &Palette) -> gpui::Div {
        div()
            .text_color(colors.fg_muted)
            .child(self.connection.clone())
    }

    fn show_code_button(&self, cx: &mut Context<Self>) -> Button {
        Button::new("show-pairing-code", "Show pairing code").on_click(cx.listener(
            |app, _, _, cx| {
                app.pairing_open = true;
                if let Some(prompt) = &mut app.pairing {
                    prompt.copied = None;
                }
                cx.notify();
            },
        ))
    }

    fn pairing_dialog(&self, cx: &mut Context<Self>) -> Option<Dialog> {
        let prompt = self.pairing.as_ref().filter(|_| self.pairing_open)?;
        let close = cx.listener(|app, _: &(), _, cx| {
            app.pairing_open = false;
            cx.notify();
        });
        let copy_button = |id: &'static str, label: &'static str, copied: Copied| {
            let done = prompt.copied == Some(copied);
            Button::new(id, if done { "Copied" } else { label })
                .icon(if done {
                    IconName::Check
                } else {
                    IconName::Copy
                })
                .on_click(cx.listener(move |app, _, _, cx| {
                    if let Some(prompt) = &mut app.pairing {
                        let text = match copied {
                            Copied::Code => &prompt.code,
                            Copied::Link => &prompt.browser_url,
                        };
                        cx.write_to_clipboard(ClipboardItem::new_string(text.clone()));
                        prompt.copied = Some(copied);
                        cx.notify();
                    }
                }))
        };
        let copy_code = copy_button("copy-pairing-code", "Copy code", Copied::Code);
        let copy_link = copy_button("copy-pairing-link", "Copy link", Copied::Link);
        let browser_url = prompt.browser_url.clone();
        let colors = cx.theme().colors.clone();
        Some(
            Dialog::new("pair-browser", "Pair a browser", move |window, cx| {
                close(&(), window, cx)
            })
            .detail(
                "Open the web app in Chrome and select Connect on that page. \
                 The code is filled in for you. Choose Allow if the browser asks.",
            )
            .child(
                div()
                    .flex()
                    .flex_wrap()
                    .items_center()
                    .justify_between()
                    .gap_2()
                    .rounded_md()
                    .bg(colors.bg)
                    .p_3()
                    .child(
                        div()
                            .text_xl()
                            .text_color(colors.fg)
                            .font_weight(gpui::FontWeight::SEMIBOLD)
                            .child(prompt.code.clone()),
                    )
                    .child(copy_code),
            )
            .child(div().text_xs().text_color(colors.fg_muted).child(format!(
                "If another browser opens, select Copy link and paste it into Chrome. \
                 The browser you pair can {}. The code works once and expires in five minutes.",
                if prompt.allow_edits {
                    "browse, play, rate tracks and fetch mixes into the library"
                } else {
                    "browse and play only"
                }
            )))
            .action(|close| {
                Button::new("close-pairing", "Close")
                    .on_click(move |_, window, cx| close(window, cx))
            })
            .action(move |_| copy_link)
            .action(move |_| {
                Button::new("open-pairing-browser", "Open web app")
                    .primary()
                    .trailing_icon(IconName::ExternalLink)
                    .on_click(move |_, _, cx| cx.open_url(&browser_url))
            }),
        )
    }

    fn install_update(&mut self, release: Release, cx: &mut Context<Self>) {
        self.installing = true;
        self.release_note.clear();
        let work = cx
            .background_executor()
            .spawn(async move { install::install(&release) });
        cx.spawn(async move |this, cx| {
            let result = work.await;
            let _ = this.update(cx, |app, cx| {
                app.installing = false;
                let result = result.and_then(|update| {
                    use std::io::Write;

                    app.browsers.clear();
                    if let Some(service) = app.service.take() {
                        app.restart = Some(stop_for_update(&service)?);
                    }
                    app.remote.stop();
                    app.pairing = None;
                    app.pairing_open = false;
                    let handoff = app
                        .restart
                        .as_ref()
                        .map(serde_json::to_vec)
                        .transpose()
                        .map_err(|e| e.to_string())?;
                    update.restart(|binary| {
                        let mut next = std::process::Command::new(binary);
                        if let (Some(origin), Some(library)) =
                            (&app.settings.origin, &app.settings.library)
                        {
                            next.arg(origin).arg(library);
                        }
                        if handoff.is_some() {
                            next.arg("--resume-update")
                                .stdin(std::process::Stdio::piped());
                        }
                        let mut child = next.spawn().map_err(|e| e.to_string())?;
                        if let Some(handoff) = handoff {
                            let result = child
                                .stdin
                                .take()
                                .ok_or_else(|| "Missing restart channel.".to_owned())
                                .and_then(|mut input| {
                                    input.write_all(&handoff).map_err(|e| e.to_string())
                                });
                            if let Err(error) = result {
                                let _ = child.kill();
                                let _ = child.wait();
                                return Err(error);
                            }
                        }
                        Ok(())
                    })
                });
                match result {
                    Ok(()) => cx.quit(),
                    Err(message) => {
                        eprintln!("Engine Companion update failed: {message}");
                        app.release_note = "Could not install the update. Try again or download the companion package.".into();
                        app.update_fallback = true;
                    }
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }
}

fn stop_for_update(service: &SharedService) -> Result<service::Restart, String> {
    service
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .stop_for_update()
}

fn newly_approved<'a>(
    before: &[service::Browser],
    now: &'a [service::Browser],
) -> Option<&'a service::Browser> {
    now.iter()
        .find(|browser| before.iter().all(|known| known.id != browser.id))
}

fn update_needed(local: &Version, available: &Version, dependency_compatible: bool) -> bool {
    available > local || (available == local && !dependency_compatible)
}

impl Render for Desktop {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let theme = cx.theme();
        let colors = theme.colors.clone();
        let font = theme.font_family.clone();
        let can_edit = self.service.is_none() && !self.starting && !self.installing;
        let library = self.library.as_ref().map_or_else(
            || "No folder selected".into(),
            |path| path.display().to_string(),
        );
        let mut connection = section(&colors, IconName::Link, "Connection")
            .child(
                div()
                    .flex()
                    .flex_col()
                    .gap_1()
                    .child("Web app address")
                    .child(if can_edit {
                        Input::new(&self.hosted_address).into_any_element()
                    } else {
                        div()
                            .text_color(colors.fg_muted)
                            .child(self.hosted_address.read(cx).text().to_owned())
                            .into_any_element()
                    }),
            )
            .child(
                div()
                    .flex()
                    .flex_col()
                    .gap_1()
                    .child("Engine library folder")
                    .child(
                        div()
                            .id("library-path")
                            .min_w_0()
                            .overflow_hidden()
                            .whitespace_nowrap()
                            .text_ellipsis_start()
                            .text_color(colors.fg_muted)
                            .when(self.library.is_some(), |path| {
                                path.tooltip(Tooltip::text(library.clone()))
                            })
                            .child(library),
                    ),
            );
        let mut actions = div().flex().flex_wrap().items_center().gap_2().min_h_7();
        if can_edit {
            actions = actions
                .child(
                    Button::new("library", "Choose folder…")
                        .icon(IconName::FolderOpen)
                        .variant(if self.library.is_none() {
                            ButtonVariant::Primary
                        } else {
                            ButtonVariant::Secondary
                        })
                        .on_click(cx.listener(|app, _, _, cx| app.choose_library(cx))),
                )
                .child(Button::new("save", "Save settings").on_click(cx.listener(
                    |app, _, _, cx| {
                        if app.save_connection(cx) {
                            app.connection = saved_note(app.library.as_deref());
                            cx.notify();
                        }
                    },
                )));
        }
        let origin = hosted_origin(self.hosted_address.read(cx).text());
        if can_edit {
            let checking = self.checking_address();
            let label = if checking {
                "Testing…"
            } else {
                "Test connection"
            };
            actions = actions.child(
                Button::new("test", label)
                    .disabled(origin.is_none() || checking)
                    .on_click(cx.listener(|app, _, _, cx| app.test_connection(cx))),
            );
        }

        if self.service.is_some() {
            connection =
                connection.child(
                    div()
                        .flex()
                        .items_center()
                        .gap_2()
                        .child(div().flex_1().min_w_0().text_color(colors.fg_muted).child(
                            "Your library is ready for approved browsers. To change these settings, disconnect. That removes access for every browser.",
                        ))
                        .child(
                            Button::new("disconnect", "Disconnect")
                                .on_click(cx.listener(|app, _, _, cx| app.connect(cx))),
                        ),
                );
        } else if can_edit {
            connection = connection.child(actions);
        }

        let browsers = self.browsers_section(&colors, can_edit, cx);
        if self.service.is_none() && !self.connection.is_empty() {
            connection = connection.child(self.status(&colors));
        }
        if can_edit
            && let Some(check) = &self.address_check
            && origin.as_deref() == Some(check.origin.as_str())
            && let Some(message) = &check.message
        {
            connection = connection.child(div().text_color(colors.fg_muted).child(message.clone()));
        }

        let update_actions = div()
            .flex()
            .flex_wrap()
            .items_center()
            .gap_2()
            .child(
                Button::new("check", "Check for updates")
                    .icon(IconName::RefreshCw)
                    .disabled(self.checking || self.installing || self.starting)
                    .on_click(cx.listener(|app, _, _, cx| app.check_updates(cx))),
            )
            .when(self.installing || self.checking, |actions| {
                actions.child(if self.installing {
                    "Updating…"
                } else {
                    "Checking…"
                })
            })
            .when(self.update_fallback, |actions| {
                actions.child(release_link("Download companion package"))
            });
        let updates_note = if !self.release_note.is_empty() {
            self.release_note.as_str()
        } else if !self.checking && !self.installing {
            if self.required() {
                "An update is required to connect."
            } else if self.dependency.is_err() {
                "Check for updates to get this app ready to connect."
            } else {
                ""
            }
        } else {
            ""
        };
        let toggle_weekly = cx.listener(|app, enabled, _, cx| {
            app.settings.weekly = *enabled;
            app.save();
            if app.settings.due(now()) {
                app.check_updates(cx);
            }
            cx.notify();
        });
        let updates = section(&colors, IconName::Download, "Updates")
            .child(
                Checkbox::new("weekly", self.settings.weekly)
                    .label("Update automatically each week")
                    .on_change(move |enabled, window, cx| toggle_weekly(&enabled, window, cx)),
            )
            .child(update_actions)
            .when(!updates_note.is_empty(), |updates| {
                updates.child(
                    div()
                        .text_color(if self.required() {
                            colors.danger
                        } else {
                            colors.fg_muted
                        })
                        .child(updates_note.to_owned()),
                )
            });
        let content = div()
            .w_full()
            .flex_none()
            .bg(colors.bg)
            .text_color(colors.fg)
            .text_sm()
            .flex()
            .flex_col()
            .gap_4()
            .p_5()
            .child(
                div()
                    .flex()
                    .items_center()
                    .gap_3()
                    .child(img(APP_ICON.clone()).size_10().flex_none())
                    .child(
                        div()
                            .text_lg()
                            .font_weight(gpui::FontWeight::SEMIBOLD)
                            .child("Engine Companion"),
                    )
                    .child(
                        div()
                            .text_color(colors.fg_muted)
                            .child(format!("v{VERSION}")),
                    )
                    .child(div().flex_1())
                    .child(
                        RadioGroup::new(
                            "theme",
                            [Choice::new("light", "Light"), Choice::new("dark", "Dark")],
                        )
                        .horizontal()
                        .selected(match self.settings.appearance {
                            Appearance::Light => "light",
                            Appearance::Dark => "dark",
                        })
                        .on_change(cx.listener(
                            |app, selected: &gpui::SharedString, _, cx| {
                                let appearance = match selected.as_ref() {
                                    "light" => Appearance::Light,
                                    "dark" => Appearance::Dark,
                                    _ => return,
                                };
                                app.set_appearance(appearance, cx);
                            },
                        )),
                    ),
            )
            .child(connection)
            .child(browsers)
            .when(remote::ENABLED, |body| body.child(self.remote_section(cx)))
            .child(updates);
        let settings = div()
            .on_children_prepainted({
                let fitted_height = self.fitted_height.clone();
                move |children, window, cx| {
                    let Some(content) = children.first() else {
                        return;
                    };
                    let viewport = window.viewport_size();
                    let max_height = window.display(cx).map_or(content.size.height, |display| {
                        display.visible_bounds().size.height - px(70.)
                    });
                    let height = content.size.height.ceil().min(max_height.max(px(180.)));
                    if fitted_height.replace(Some(height)) != Some(height)
                        && viewport.height != height
                    {
                        window.on_next_frame(move |window, _| {
                            window.resize(size(window.viewport_size().width, height));
                        });
                    }
                }
            })
            .id("companion-settings")
            .size_full()
            .bg(colors.bg)
            .overflow_y_scroll()
            .child(content);
        FocusScope::new(&self.focus)
            .root()
            .size_full()
            .font_family(font)
            .child(settings)
            .children(self.pairing_dialog(cx))
            .children(self.remote_dialog(cx))
    }
}

fn release_link(label: &'static str) -> Button {
    Button::new("release-link", label)
        .variant(ButtonVariant::Link)
        .trailing_icon(IconName::ExternalLink)
        .on_click(|_, _, cx| cx.open_url(releases::PAGE))
}

fn section(colors: &Palette, icon: IconName, title: &'static str) -> gpui::Div {
    div()
        .flex()
        .flex_col()
        .flex_none()
        .gap_3()
        .p_4()
        .rounded_lg()
        .border_1()
        .border_color(colors.active)
        .bg(colors.surface)
        .child(
            div()
                .flex()
                .items_center()
                .gap_2()
                .font_weight(gpui::FontWeight::SEMIBOLD)
                .child(Icon::new(icon).color(colors.fg_muted))
                .child(title),
        )
}

fn apply_appearance(appearance: Appearance, cx: &mut App) {
    let (mode, window) = match appearance {
        Appearance::Light => (Mode::Light, WindowAppearance::Light),
        Appearance::Dark => (Mode::Dark, WindowAppearance::Dark),
    };
    cx.set_window_appearance(Some(window));
    Theme::set_mode_now(mode, cx);
}

gpui::actions!(engine_companion, [Quit]);

/// Closing the only window also quits, so its shortcut does the same.
/// `KeyBinding::new` panics on GPUI's `secondary-` prefix, which needs the system named.
fn quit_keys() -> [KeyBinding; 2] {
    let (quit, close) = if cfg!(target_os = "macos") {
        ("cmd-q", "cmd-w")
    } else {
        ("ctrl-q", "ctrl-w")
    };
    [
        KeyBinding::new(quit, Quit, None),
        KeyBinding::new(close, Quit, None),
    ]
}

fn install_menu(cx: &mut App) {
    cx.on_action(|_: &Quit, cx| cx.quit());
    cx.bind_keys(quit_keys());
    cx.set_menus([
        Menu::new("Engine Companion").items([MenuItem::action("Quit Engine Companion", Quit)])
    ]);
}

fn initialize_ui(cx: &mut App) {
    ely_core::init(cx).expect("initialize Ely");
    if let Err(error) = cx
        .text_system()
        .add_fonts(vec![Cow::Borrowed(include_bytes!(
            "../assets/JetBrainsMono.ttf"
        ))])
    {
        eprintln!("Could not load JetBrains Mono: {error}");
    }
    Theme::update(cx, |theme| theme.font_family = "JetBrains Mono".into());
    let mut light_palette = Palette::light(false);
    light_palette.border = rgb(0xc4c2c0).into();
    light_palette.border_strong = rgb(0x909090).into();
    Theme::set_palette(Mode::Light, Some(light_palette), cx);
    let mut dark_palette = Palette::dark(false);
    dark_palette.border = rgb(0x5a5a5a).into();
    dark_palette.border_strong = rgb(0x797979).into();
    Theme::set_palette(Mode::Dark, Some(dark_palette), cx);
}

fn main() {
    let mut args = std::env::args_os().skip(1);
    let origin = args.next().and_then(|value| value.into_string().ok());
    if origin.as_deref() == Some("--version") {
        println!("{VERSION}");
        return;
    }
    let library = args.next().map(PathBuf::from);
    let restart = if args.next().as_deref() == Some(std::ffi::OsStr::new("--resume-update")) {
        match serde_json::from_reader(std::io::stdin().lock()) {
            Ok(state) => Some(state),
            Err(_) => {
                eprintln!("Cannot read update handoff.");
                return;
            }
        }
    } else {
        None
    };
    gpui_platform::application()
        .with_assets(Assets)
        .run(move |cx: &mut App| {
            initialize_ui(cx);
            install_menu(cx);
            let path = Settings::path().expect("user state directory");
            let (settings, release_note) = match Settings::load_from_disk(&path) {
                Ok(settings) => (settings, String::new()),
                Err(error) => (
                    Settings {
                        weekly: false,
                        ..Settings::default()
                    },
                    format!("Settings could not be loaded: {error}"),
                ),
            };
            apply_appearance(settings.appearance, cx);
            cx.on_window_closed(|cx, _| {
                if cx.windows().is_empty() {
                    cx.spawn(async |cx| {
                        cx.update(|cx| cx.quit());
                    })
                    .detach();
                }
            })
            .detach();
            let bounds = Bounds::centered(None, size(px(580.), px(640.)), cx);
            cx.open_window(
                WindowOptions {
                    titlebar: Some(gpui::TitlebarOptions {
                        title: Some("Engine Companion".into()),
                        ..Default::default()
                    }),
                    window_bounds: Some(WindowBounds::Windowed(bounds)),
                    is_resizable: false,
                    ..Default::default()
                },
                |window, cx| {
                    cx.new(|cx| {
                        let focus = cx.focus_handle();
                        window.focus(&focus, cx);
                        let library = library.or_else(|| settings.library.clone());
                        let origin = origin.or_else(|| settings.origin.clone());
                        let hosted_address = cx.new(|cx| {
                            let mut input = TextInput::new(window, cx)
                                .label("Web app address")
                                .placeholder("https://music.example.com");
                            input.set_text(origin.unwrap_or_default(), cx);
                            input
                        });
                        cx.subscribe(&hosted_address, |_, _, event, cx| {
                            if *event == InputEvent::Changed {
                                cx.notify();
                            }
                        })
                        .detach();
                        let mut app = Desktop {
                            focus,
                            path,
                            settings,
                            local: Version::parse(VERSION).expect("package version"),
                            dependency: service::check(),
                            release_note,
                            update_fallback: false,
                            connection: String::new(),
                            checking: false,
                            starting: false,
                            service: None,
                            address_check: None,
                            browsers: Vec::new(),
                            browser_labels: Vec::new(),
                            allow_edits: false,
                            inviting: false,
                            pairing: None,
                            pairing_open: false,
                            fitted_height: Rc::default(),
                            restart,
                            installing: false,
                            hosted_address,
                            library,
                            remote: remote::Panel::default(),
                        };
                        app.remote_request(serde_json::json!({"action": "status"}), cx);
                        if app.restart.is_some() {
                            app.connect(cx);
                        }
                        if app.settings.due(now()) {
                            app.check_updates(cx);
                        }
                        cx.spawn(async |this, cx| {
                            loop {
                                let delay = this
                                    .update(cx, |app, _| {
                                        if !app.settings.weekly {
                                            return releases::WEEK;
                                        }
                                        app.settings.checked.map_or(releases::WEEK, |last| {
                                            (last.saturating_add(releases::WEEK))
                                                .saturating_sub(now())
                                                .clamp(1, releases::WEEK)
                                        })
                                    })
                                    .unwrap_or(releases::WEEK);
                                cx.background_executor()
                                    .timer(Duration::from_secs(delay))
                                    .await;
                                if this
                                    .update(cx, |app, cx| {
                                        if app.settings.due(now()) {
                                            app.check_updates(cx);
                                        }
                                    })
                                    .is_err()
                                {
                                    break;
                                }
                            }
                        })
                        .detach();
                        app
                    })
                },
            )
            .expect("open Engine Companion");
            cx.activate(true);
        });
}

#[cfg(test)]
mod tests {
    use super::{
        check_web_app, hosted_origin, newly_approved, quit_keys, saved_note, service::Browser,
        update_needed,
    };
    use semver::Version;
    use std::{
        io::{BufRead, BufReader, Write},
        net::TcpListener,
        time::Duration,
    };

    #[test]
    fn connection_test_reports_the_servers_response_to_one_head_request() {
        for (response, expected) in [
            ("204 No Content", "The web app address responded."),
            ("303 See Other", "The web app address returned HTTP 303."),
            (
                "503 Service Unavailable",
                "The web app address returned HTTP 503.",
            ),
        ] {
            let listener = TcpListener::bind("127.0.0.1:0").unwrap();
            let address = listener.local_addr().unwrap();
            let client = std::thread::spawn(move || check_web_app(&format!("http://{address}")));
            listener.set_nonblocking(true).unwrap();
            let deadline = std::time::Instant::now() + Duration::from_secs(6);
            let mut connection = loop {
                match listener.accept() {
                    Ok((connection, _)) => break connection,
                    Err(error)
                        if error.kind() == std::io::ErrorKind::WouldBlock
                            && std::time::Instant::now() < deadline =>
                    {
                        std::thread::sleep(Duration::from_millis(5));
                    }
                    Err(error) => panic!("no connection test request: {error}"),
                }
            };
            connection
                .set_read_timeout(Some(Duration::from_secs(2)))
                .unwrap();
            let mut headers = BufReader::new(&connection).lines();
            assert_eq!(headers.next().unwrap().unwrap(), "HEAD / HTTP/1.1");
            assert!(headers.any(|line| line.unwrap().is_empty()));
            write!(
                connection,
                "HTTP/1.1 {response}\r\nLocation: /other\r\nContent-Length: 0\r\n\r\n"
            )
            .unwrap();
            assert_eq!(client.join().unwrap(), expected);
            assert_eq!(
                listener.accept().unwrap_err().kind(),
                std::io::ErrorKind::WouldBlock
            );
        }
    }

    #[test]
    fn quit_shortcuts_use_the_platform_key() {
        for (binding, key) in quit_keys().iter().zip(["q", "w"]) {
            let [keystroke] = binding.keystrokes() else {
                panic!("one keystroke");
            };
            assert_eq!(keystroke.key(), key);
            assert_eq!(keystroke.modifiers().platform, cfg!(target_os = "macos"));
            assert_eq!(keystroke.modifiers().control, !cfg!(target_os = "macos"));
        }
    }

    #[test]
    fn installs_newer_releases_or_repairs_the_current_package() {
        let installed = Version::new(2, 0, 0);
        let newer = Version::new(3, 0, 0);
        let older = Version::new(1, 0, 0);
        assert!(update_needed(&installed, &newer, true));
        assert!(update_needed(&installed, &newer, false));
        assert!(update_needed(&installed, &installed, false));
        assert!(!update_needed(&installed, &installed, true));
        assert!(!update_needed(&installed, &older, true));
        assert!(!update_needed(&installed, &older, false));
    }

    #[test]
    fn saving_a_folder_that_is_not_a_library_says_so() {
        let folder = tempfile::tempdir().unwrap();
        assert!(saved_note(Some(folder.path())).contains("not an Engine library"));
        std::fs::create_dir(folder.path().join("Database2")).unwrap();
        std::fs::write(folder.path().join("Database2/m.db"), "").unwrap();
        assert_eq!(
            saved_note(Some(folder.path())),
            "Connection settings saved."
        );
    }

    #[test]
    fn a_used_code_is_recognized_by_the_browser_it_approved() {
        let browser = |id: &str| -> Browser {
            serde_json::from_value(serde_json::json!({
                "id": id, "allow_edits": false, "expires_at": "2026-01-01T12:00:00Z"
            }))
            .unwrap()
        };
        let before = [browser("one"), browser("two")];
        assert_eq!(newly_approved(&before, &before), None);
        assert_eq!(newly_approved(&before, &before[1..]), None);
        let now = [browser("two"), browser("three")];
        assert_eq!(newly_approved(&before, &now), Some(&now[1]));
    }

    #[test]
    fn connection_requires_a_hosted_https_origin() {
        assert_eq!(
            hosted_origin(" https://Music.Example.com:8443/ "),
            Some("https://music.example.com:8443".into())
        );
        for invalid in [
            "http://music.example.com",
            "https://person@music.example.com",
            "https://music.example.com/settings",
            "https://music.example.com/?query=value",
            "https://music.example.com/#section",
        ] {
            assert_eq!(hosted_origin(invalid), None, "{invalid}");
        }
    }
}
