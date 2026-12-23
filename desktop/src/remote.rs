//! Remote access: enrolls this computer with an account and ends that again.

use super::{Desktop, section, service};
use ely_core::{
    buttons::{Button, ButtonVariant},
    forms::{Checkbox, Choice, RadioGroup},
    overlays::Dialog,
    primitives::IconName,
    theme::ActiveTheme,
};
use gpui::{AnyElement, ClipboardItem, Context, FontWeight, SharedString, div, prelude::*};
use serde::Deserialize;
use serde_json::{Value, json};
use std::{
    path::{Path, PathBuf},
    time::Duration,
};

/// The hosted account service this needs is not public yet, so released packages
/// leave remote access out. Build with `--features remote-access` to work on it.
pub(crate) const ENABLED: bool = cfg!(feature = "remote-access");

const POLL: Duration = Duration::from_secs(2);
/// How soon this app notices that the account removed the laptop.
const REFRESH: Duration = Duration::from_secs(60);

#[derive(Clone, Deserialize)]
pub(crate) struct Account {
    pub id: String,
    pub name: String,
    pub email: String,
    pub email_verified: bool,
    pub provider: String,
}

#[derive(Clone, Deserialize)]
pub(crate) struct Library {
    pub key: String,
    pub name: String,
    #[serde(default)]
    pub allow_edits: bool,
}

#[derive(Deserialize)]
struct Ready {
    event: String,
    libraries: Vec<Library>,
}

/// One answer of `engine-cli api companion remote`. Each action fills its own fields.
#[derive(Default, Deserialize)]
#[serde(default)]
pub(crate) struct Reply {
    error: Option<String>,
    state: Option<String>,
    reachable: bool,
    name: String,
    account: Option<Account>,
    libraries: Vec<Library>,
    code: Option<String>,
    browser_url: String,
    removed: bool,
    service_told: bool,
}

/// The Engine CLI process that holds this computer's credential, for one origin and library.
pub(crate) struct Session {
    control: service::Control,
    pub library: Library,
    scope: (String, PathBuf),
}

impl Session {
    fn start(origin: String, library: PathBuf) -> Result<Self, String> {
        let mut control = service::Control::spawn(|command| {
            command
                .args([
                    "api",
                    "companion",
                    "remote",
                    "--origin",
                    &origin,
                    "--library",
                ])
                .arg(&library)
                .args(service::decoder_args());
        })?;
        let ready: Ready = serde_json::from_str(&control.line()?)
            .map_err(|_| "Could not start remote access. Check for updates, then try again.")?;
        let first = ready
            .libraries
            .into_iter()
            .next()
            .filter(|_| ready.event == "ready")
            .ok_or("Library unavailable")?;
        Ok(Self {
            control,
            library: first,
            scope: (origin, library),
        })
    }

    fn request(&mut self, request: &Value) -> Result<Reply, String> {
        serde_json::from_str(&self.control.request(request)?)
            .map_err(|_| "Remote access stopped. Try again.".into())
    }
}

#[derive(Default)]
pub(crate) enum View {
    /// Not asked yet, or the last question failed.
    #[default]
    Unknown,
    Off,
    Code {
        code: String,
        browser_url: String,
        copied: bool,
    },
    Approve(Account),
    On {
        name: String,
        account: Option<Account>,
        libraries: Vec<Library>,
        reachable: bool,
    },
}

#[derive(Default)]
pub(crate) struct Panel {
    pub session: Option<Session>,
    pub view: View,
    pub note: String,
    pub allow_edits: bool,
    pub confirming_removal: bool,
    /// The key and name of the library selected in this app, once Engine CLI opened it.
    pub selected: Option<(String, String)>,
    /// The saved key cannot be read, so only removing it helps.
    pub damaged: bool,
    recheck: bool,
    busy: bool,
    queued: Option<Value>,
    /// Counts requests and restarts. A reply or timer from an earlier one is ignored.
    turn: u64,
}

fn message(code: &str) -> String {
    match code {
        "remote_unreachable" => {
            "Could not reach the web app. Check your connection, then try again."
        }
        "enrollment_not_found" => "The code expired. Turn on remote access again for a new one.",
        "enrollment_account_changed" => {
            "Another account used this code. Turn on remote access again for a new one."
        }
        "enrollment_unavailable" => {
            "The web app is busy with other laptops. Try again in a few minutes."
        }
        "device_limit_reached" => {
            "This account has too many laptops. Remove one in the web app’s Settings, then try again."
        }
        "remote_state_unreadable" | "remote_state_unwritable" => {
            "Could not use the saved remote access key. Remove remote access, then turn it on again."
        }
        _ => "Remote access did not work. Check for updates, then try again.",
    }
    .into()
}

fn access(edits: bool) -> &'static str {
    if edits {
        "browse, play and rate tracks"
    } else {
        "browse and play only"
    }
}

impl Panel {
    /// What to ask next without the person doing anything.
    fn follow_up(&self) -> Option<(Duration, &'static str)> {
        match self.view {
            View::Code { .. } => Some((POLL, "poll")),
            View::On { .. } => Some((REFRESH, "status")),
            _ if self.recheck => Some((Duration::ZERO, "status")),
            _ => None,
        }
    }

    /// Shows what an action answered.
    fn apply(&mut self, action: &str, reply: Reply) {
        (self.damaged, self.recheck) = (false, false);
        if let Some(code) = reply.error {
            self.note = message(&code);
            self.damaged = code.starts_with("remote_state");
            // A lost reply keeps the code or approval open: trying again is safe.
            let starting = matches!(action, "enroll" | "poll" | "approve");
            if code == "device_not_enrolled" || (starting && code != "remote_unreachable") {
                self.view = View::Off;
            }
            self.recheck = code == "device_already_enrolled";
            return;
        }
        self.note.clear();
        if reply.removed || action == "cancel" {
            if reply.removed && !reply.service_told {
                self.note = "This laptop can no longer be used remotely. The web app could not be told, so also remove it there in Settings.".into();
            }
            self.view = View::Off;
            return;
        }
        if let Some(code) = reply.code {
            self.view = View::Code {
                code,
                browser_url: reply.browser_url,
                copied: false,
            };
            return;
        }
        match reply.state.as_deref() {
            Some("pending") => {}
            Some("claimed") => {
                if let Some(account) = reply.account {
                    self.allow_edits = false;
                    self.view = View::Approve(account);
                }
            }
            Some("on") => {
                self.view = View::On {
                    name: reply.name,
                    account: reply.account,
                    libraries: reply.libraries,
                    reachable: reply.reachable,
                };
            }
            Some("removed") => {
                self.view = View::Off;
                self.note = "This laptop was removed from the account, so your other devices can no longer use it. Turn on remote access to add it again.".into();
            }
            _ => self.view = View::Off,
        }
    }

    /// Ends the process. The saved enrollment stays.
    pub fn stop(&mut self) {
        *self = Self {
            turn: self.turn + 1,
            ..Self::default()
        };
    }
}

fn runs_on(scope: Option<&(String, PathBuf)>, origin: &str, library: &Path) -> bool {
    scope.is_some_and(|(saved, path)| saved == origin && path == library)
}

impl Desktop {
    /// Asks Engine CLI for one thing at a time. A request made meanwhile runs next.
    pub(crate) fn remote_request(&mut self, request: Value, cx: &mut Context<Self>) {
        if self.remote.busy {
            self.remote.queued = Some(request);
            return;
        }
        let (Some(origin), Some(library)) =
            (self.settings.origin.clone(), self.settings.library.clone())
        else {
            return;
        };
        if !ENABLED || self.required() || self.dependency.is_err() || self.installing {
            return;
        }
        self.remote.busy = true;
        self.remote.turn += 1;
        let turn = self.remote.turn;
        let session = self
            .remote
            .session
            .take()
            .filter(|session| runs_on(Some(&session.scope), &origin, &library));
        let action = request["action"].as_str().unwrap_or_default().to_owned();
        let work = cx.background_executor().spawn(async move {
            let mut session = match session {
                Some(session) => session,
                None => Session::start(origin, library)?,
            };
            let reply = session.request(&request)?;
            Ok::<_, String>((session, reply))
        });
        cx.spawn(async move |this, cx| {
            let result = work.await;
            let follow_up = this.update(cx, |app, cx| {
                if app.remote.turn != turn {
                    return None;
                }
                app.remote.busy = false;
                let queued = app.remote.queued.take();
                match result {
                    Ok((session, reply)) => {
                        app.remote.selected =
                            Some((session.library.key.clone(), session.library.name.clone()));
                        app.remote.session = Some(session);
                        // The person already asked for something else, whose answer decides.
                        if queued.is_none() {
                            app.remote.apply(&action, reply);
                        }
                    }
                    Err(note) => {
                        app.remote.view = View::Unknown;
                        app.remote.note = note;
                    }
                }
                cx.notify();
                if let Some(next) = queued {
                    app.remote_request(next, cx);
                    return None;
                }
                app.remote.follow_up()
            });
            if let Ok(Some((delay, action))) = follow_up {
                cx.background_executor().timer(delay).await;
                let _ = this.update(cx, |app, cx| {
                    if app.remote.turn == turn {
                        app.remote_request(json!({"action": action}), cx);
                    }
                });
            }
        })
        .detach();
        cx.notify();
    }

    fn share(&mut self, action: &str, edits: bool, cx: &mut Context<Self>) {
        let Some((key, _)) = self.remote.selected.clone() else {
            return;
        };
        let mut request =
            json!({"action": action, "libraries": [{"key": key, "allow_edits": edits}]});
        if let View::Approve(account) = &self.remote.view {
            request["account_id"] = json!(account.id);
        }
        self.remote_request(request, cx);
    }

    pub(crate) fn remote_section(&self, cx: &mut Context<Self>) -> gpui::Div {
        let colors = cx.theme().colors.clone();
        let muted = |text: String| div().text_color(colors.fg_muted).child(text);
        let busy = self.remote.busy;
        let ready = self.dependency.is_ok() && !self.required() && !self.installing;
        let saved = self.settings.origin.is_some() && self.settings.library.is_some();
        let mut panel = section(&colors, IconName::Globe, "Remote access");
        let mut actions = div().flex().flex_wrap().items_center().gap_2().min_h_7();
        if let View::On {
            name,
            account,
            libraries,
            reachable,
        } = &self.remote.view
        {
            let owner = account
                .as_ref()
                .map_or_else(String::new, |account| format!(" with {}", person(account)));
            panel = panel.child(div().child(format!("“{name}” is shared{owner}.")));
            for library in libraries {
                panel = panel.child(muted(format!(
                    "{} · {}",
                    library.name,
                    access(library.allow_edits)
                )));
            }
            if libraries.is_empty() {
                panel = panel.child(muted("No library is shared.".into()));
            }
            if !reachable {
                panel = panel.child(muted(
                    "The web app cannot be reached, so your other devices cannot use this laptop now. Remote access stays on and reconnects by itself.".into(),
                ));
            }
            match self.remote.selected.as_ref().map(|(key, _)| {
                libraries
                    .iter()
                    .find(|library| &library.key == key)
                    .map(|library| library.allow_edits)
            }) {
                Some(Some(edits)) => {
                    let change = cx.listener(|app, edits: &bool, _, cx| {
                        app.share("libraries", *edits, cx);
                    });
                    panel = panel.child(
                        Checkbox::new("remote-edits", edits)
                            .label("Allow rating tracks from your other devices")
                            .disabled(busy || !ready)
                            .on_change(move |edits, window, cx| change(&edits, window, cx)),
                    );
                }
                Some(None) => {
                    actions = actions.child(
                        Button::new("remote-share", "Share the selected folder instead")
                            .disabled(busy || !ready)
                            .on_click(
                                cx.listener(|app, _, _, cx| app.share("libraries", false, cx)),
                            ),
                    );
                }
                None => {}
            }
            actions = actions.child(
                Button::new("remote-remove", "Turn off remote access")
                    .disabled(busy || !ready)
                    .on_click(cx.listener(|app, _, _, cx| {
                        app.remote.confirming_removal = true;
                        cx.notify();
                    })),
            );
        } else {
            panel = panel.child(muted(
                "Use this library from your other devices. Sign in on the web, then approve here."
                    .into(),
            ));
            if !saved {
                panel = panel.child(muted("Save the connection settings first.".into()));
            }
            if self.remote.damaged {
                actions = actions.child(
                    Button::new("remote-reset", "Remove remote access")
                        .disabled(busy || !ready || !saved)
                        .on_click(cx.listener(|app, _, _, cx| {
                            app.remote.confirming_removal = true;
                            cx.notify();
                        })),
                );
            }
            actions = actions.child(
                Button::new("remote-enroll", "Turn on remote access")
                    .icon(IconName::Globe)
                    .loading(busy)
                    .disabled(busy || !ready || !saved)
                    .on_click(cx.listener(|app, _, _, cx| {
                        app.remote_request(json!({"action": "enroll"}), cx)
                    })),
            );
        }
        panel
            .when(!self.remote.note.is_empty(), |panel| {
                panel.child(div().child(self.remote.note.clone()))
            })
            .child(actions)
    }

    pub(crate) fn remote_dialog(&self, cx: &mut Context<Self>) -> Option<AnyElement> {
        if self.remote.confirming_removal {
            let close = cx.listener(|app, _: &(), _, cx| {
                app.remote.confirming_removal = false;
                cx.notify();
            });
            let remove = cx
                .listener(|app, _: &(), _, cx| app.remote_request(json!({"action": "remove"}), cx));
            return Some(
                // ConfirmDialog keeps its message on one line and would cut this one off.
                Dialog::new(
                    "remote-removal",
                    "Turn off remote access?",
                    move |window, cx| close(&(), window, cx),
                )
                .held()
                .detail("Your other devices lose access to this laptop now. Your library, its music and browsers on this laptop are not affected.")
                .action(|close| {
                    Button::new("keep-remote", "Cancel")
                        .on_click(move |_, window, cx| close(window, cx))
                })
                .action(move |close| {
                    Button::new("confirm-remote-removal", "Turn off")
                        .variant(ButtonVariant::Danger)
                        .on_click(move |_, window, cx| {
                            close(window, cx);
                            remove(&(), window, cx);
                        })
                })
                .into_any_element(),
            );
        }
        let cancel = cx.listener(|app, _: &(), _, cx| {
            app.remote.view = View::Off;
            app.remote.note.clear();
            app.remote_request(json!({"action": "cancel"}), cx);
            cx.notify();
        });
        let colors = cx.theme().colors.clone();
        match &self.remote.view {
            View::Code {
                code,
                browser_url,
                copied,
            } => {
                let copy = cx.listener(|app, _, _, cx| {
                    if let View::Code { code, copied, .. } = &mut app.remote.view {
                        cx.write_to_clipboard(ClipboardItem::new_string(code.clone()));
                        *copied = true;
                        cx.notify();
                    }
                });
                let browser_url = browser_url.clone();
                Some(
                    Dialog::new(
                        "remote-code",
                        "Add this laptop to your account",
                        move |window, cx| cancel(&(), window, cx),
                    )
                    .held()
                    .detail("Sign in on the web and enter this code. Nothing is shared until you approve it here.")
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
                                    .font_weight(FontWeight::SEMIBOLD)
                                    .child(code.clone()),
                            )
                            .child(
                                Button::new(
                                    "copy-remote-code",
                                    if *copied { "Copied" } else { "Copy code" },
                                )
                                .icon(if *copied { IconName::Check } else { IconName::Copy })
                                .on_click(copy),
                            ),
                    )
                    .child(
                        div()
                            .text_sm()
                            .text_color(colors.fg_muted)
                            .child(if self.remote.note.is_empty() {
                                "Waiting for you to sign in. The code lasts 10 minutes.".to_owned()
                            } else {
                                self.remote.note.clone()
                            }),
                    )
                    .action(|close| {
                        Button::new("cancel-remote", "Cancel")
                            .on_click(move |_, window, cx| close(window, cx))
                    })
                    .action(move |_| {
                        Button::new("open-remote-browser", "Open web app")
                            .primary()
                            .trailing_icon(IconName::ExternalLink)
                            .on_click(move |_, _, cx| cx.open_url(&browser_url))
                    })
                    .into_any_element(),
                )
            }
            View::Approve(account) => {
                let approve = cx.listener(|app, _, _, cx| {
                    let edits = app.remote.allow_edits;
                    app.share("approve", edits, cx);
                });
                let busy = self.remote.busy;
                let library = self
                    .remote
                    .selected
                    .as_ref()
                    .map_or("this library", |(_, name)| name.as_str());
                let row = |label: &'static str, value: String| {
                    div()
                        .flex()
                        .gap_3()
                        .child(
                            div()
                                .w_20()
                                .flex_none()
                                .text_color(colors.fg_muted)
                                .child(label),
                        )
                        .child(div().min_w_0().flex_1().text_color(colors.fg).child(value))
                };
                Some(
                    Dialog::new(
                        "remote-approval",
                        "Share with this account?",
                        move |window, cx| cancel(&(), window, cx),
                    )
                    .held()
                    .detail("Approve only if this is your own account.")
                    .child(
                        div()
                            .flex()
                            .flex_col()
                            .gap_1()
                            .rounded_md()
                            .bg(colors.bg)
                            .p_3()
                            .child(row("Name", account.name.clone()))
                            .child(row("Email", email(account)))
                            .child(row("Sign-in", account.provider.clone())),
                    )
                    .child(
                        div()
                            .text_sm()
                            .text_color(colors.fg)
                            .child(format!("“{library}” will be available to this account.")),
                    )
                    .child(
                        RadioGroup::new(
                            "remote-scope",
                            [
                                Choice::new("read", "Browse and play only"),
                                Choice::new("edit", "Browse, play and rate tracks"),
                            ],
                        )
                        .selected(if self.remote.allow_edits {
                            "edit"
                        } else {
                            "read"
                        })
                        .on_change(cx.listener(
                            |app, selected: &SharedString, _, cx| {
                                app.remote.allow_edits = selected.as_ref() == "edit";
                                cx.notify();
                            },
                        )),
                    )
                    .when(!self.remote.note.is_empty(), |dialog| {
                        dialog.child(
                            div()
                                .text_color(colors.danger)
                                .child(self.remote.note.clone()),
                        )
                    })
                    .action(|close| {
                        Button::new("reject-remote", "Don’t share")
                            .on_click(move |_, window, cx| close(window, cx))
                    })
                    .action(move |_| {
                        Button::new("approve-remote", "Approve")
                            .variant(ButtonVariant::Primary)
                            .loading(busy)
                            .disabled(busy)
                            .on_click(approve)
                    })
                    .into_any_element(),
                )
            }
            _ => None,
        }
    }
}

fn person(account: &Account) -> &str {
    if account.email.is_empty() {
        &account.name
    } else {
        &account.email
    }
}

fn email(account: &Account) -> String {
    match (account.email.is_empty(), account.email_verified) {
        (true, _) => "Not given".into(),
        (false, true) => account.email.clone(),
        (false, false) => format!("{}\nNot verified by {}", account.email, account.provider),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn reply(text: &str) -> Reply {
        serde_json::from_str(text).unwrap()
    }

    #[test]
    fn nothing_is_shared_until_the_shown_account_is_approved() {
        let mut panel = Panel::default();
        panel.apply(
            "enroll",
            reply(
                r#"{"code":"ABCD 1234","browser_url":"https://music.example.com/remote/enroll"}"#,
            ),
        );
        panel.apply("poll", reply(r#"{"state":"pending","reachable":true}"#));
        assert_eq!(panel.follow_up(), Some((POLL, "poll")));
        // A dropped connection keeps the code, and polling continues.
        panel.apply("poll", reply(r#"{"error":"remote_unreachable"}"#));
        assert_eq!(panel.follow_up(), Some((POLL, "poll")));
        assert!(!panel.note.is_empty());
        panel.allow_edits = true;
        panel.apply(
            "poll",
            reply(r#"{"state":"claimed","reachable":true,"account":{"id":"a","name":"Avery","email":"avery@example.com","email_verified":false,"provider":"id.example.com"}}"#)
        );
        assert_eq!(panel.follow_up(), None);
        let View::Approve(account) = &panel.view else {
            panic!("the account was not shown")
        };
        assert_eq!(
            email(account),
            "avery@example.com\nNot verified by id.example.com"
        );
        assert!(!panel.allow_edits, "edits must be chosen for each approval");
        // Approving again after a lost reply is safe, so the dialog stays.
        panel.apply("approve", reply(r#"{"error":"remote_unreachable"}"#));
        assert!(matches!(panel.view, View::Approve(_)));
        panel.apply(
            "approve",
            reply(r#"{"state":"on","reachable":true,"name":"Studio","libraries":[{"key":"a","name":"Engine Library","allow_edits":true}]}"#),
        );
        assert!(
            matches!(&panel.view, View::On { reachable: true, libraries, .. } if libraries[0].allow_edits)
        );
        assert_eq!(panel.follow_up(), Some((REFRESH, "status")));
        // A refused change is not the end of remote access.
        panel.apply("libraries", reply(r#"{"error":"invalid_request"}"#));
        assert!(matches!(panel.view, View::On { .. }) && !panel.note.is_empty());
    }

    #[test]
    fn an_ended_enrollment_says_why() {
        for (action, answer, note) in [
            (
                "status",
                r#"{"state":"removed"}"#,
                "removed from the account",
            ),
            (
                "remove",
                r#"{"removed":true,"service_told":false}"#,
                "also remove it there",
            ),
            ("remove", r#"{"removed":true,"service_told":true}"#, ""),
            ("cancel", r#"{"cancelled":true}"#, ""),
            ("status", r#"{"state":"off"}"#, ""),
            ("poll", r#"{"error":"enrollment_not_found"}"#, "expired"),
            (
                "approve",
                r#"{"error":"enrollment_account_changed"}"#,
                "Another account",
            ),
            (
                "enroll",
                r#"{"error":"a_future_code"}"#,
                "Check for updates",
            ),
        ] {
            let mut panel = Panel::default();
            panel.apply(action, reply(answer));
            assert_eq!(panel.follow_up(), None);
            assert!(matches!(panel.view, View::Off), "{answer}");
            assert!(
                panel.note.contains(note) && panel.note.is_empty() == note.is_empty(),
                "{answer}: {}",
                panel.note
            );
        }
        let mut panel = Panel::default();
        panel.apply("status", reply(r#"{"error":"remote_state_unreadable"}"#));
        assert!(panel.damaged, "a damaged key can be removed");
        // This laptop is on after all, so its state is read instead of offering a code.
        panel.apply("enroll", reply(r#"{"error":"device_already_enrolled"}"#));
        assert_eq!(panel.follow_up(), Some((Duration::ZERO, "status")));
    }

    #[test]
    fn a_changed_connection_ignores_earlier_answers() {
        let mut panel = Panel {
            busy: true,
            queued: Some(json!({"action": "poll"})),
            ..Panel::default()
        };
        panel.stop();
        assert!(panel.turn == 1 && !panel.busy && panel.queued.is_none());
        let scope = ("https://music.example.com".to_owned(), PathBuf::from("/a"));
        assert!(runs_on(
            Some(&scope),
            "https://music.example.com",
            Path::new("/a")
        ));
        assert!(!runs_on(
            Some(&scope),
            "https://music.example.com",
            Path::new("/b")
        ));
        assert!(!runs_on(
            Some(&scope),
            "https://other.example.com",
            Path::new("/a")
        ));
        assert!(!runs_on(None, "https://music.example.com", Path::new("/a")));
    }
}
