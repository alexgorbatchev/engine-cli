mod install;
mod releases;
mod service;

use ely_core::{
    Assets,
    buttons::{Button, ButtonVariant, SegmentedControl},
    forms::{Checkbox, Input, InputEvent, TextInput},
    primitives::{FocusScope, Icon, IconName},
    theme::{ActiveTheme, ControlSize, Mode, Palette, Theme},
};
use gpui::{
    App, Bounds, Context, Entity, FocusHandle, PathPromptOptions, Window, WindowAppearance,
    WindowBounds, WindowOptions, div, prelude::*, px, rgb, size,
};
use releases::{Appearance, Release, Settings};
use semver::Version;
use std::{
    borrow::Cow,
    path::PathBuf,
    time::{Duration, SystemTime, UNIX_EPOCH},
};

const VERSION: &str = env!("CARGO_PKG_VERSION");
fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs()
}

struct Desktop {
    focus: FocusHandle,
    path: PathBuf,
    settings: Settings,
    local: Version,
    dependency: Result<String, String>,
    release_note: String,
    connection: String,
    checking: bool,
    starting: bool,
    service: Option<service::Service>,
    restart: Option<service::Restart>,
    installing: bool,
    hosted_address: Entity<TextInput>,
    library: Option<PathBuf>,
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
                    Ok(Ok(Some(folders))) => app.library = folders.into_iter().next(),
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
            self.connection = "Enter the HTTPS address of your hosted Engine web app.".into();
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
        }
        true
    }

    fn required(&self) -> bool {
        self.settings
            .release
            .as_ref()
            .is_some_and(|release| self.local < release.minimum)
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

    fn check_release(&mut self, cx: &mut Context<Self>) {
        if self.checking {
            return;
        }
        self.checking = true;
        self.settings.checked = Some(now());
        self.save();
        let fetch = cx.background_executor().spawn(async { Release::fetch() });
        cx.spawn(async move |this, cx| {
            let result = fetch.await;
            let _ = this.update(cx, |app, cx| {
                app.checking = false;
                match result {
                    Ok(release) => {
                        app.settings.release = Some(release);
                        app.release_note = "Release check complete.".into();
                        app.save();
                        if app.required() {
                            if let Some(mut service) = app.service.take() {
                                match service.stop_for_update() {
                                    Ok(state) => app.restart = Some(state),
                                    Err(error) => app.release_note = error,
                                }
                            }
                            app.connection.clear();
                        }
                    }
                    Err(_) => {
                        app.release_note =
                            "Could not reach the release feed. Check again later.".into()
                    }
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn connect(&mut self, cx: &mut Context<Self>) {
        if self.service.take().is_some() {
            self.connection.clear();
            cx.notify();
            return;
        }
        if self.installing || self.starting || self.required() || self.dependency.is_err() {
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
        let restoring = restart.is_some();
        let work = cx
            .background_executor()
            .spawn(async move { (service::start(&origin, &library, restart.as_ref()), restart) });
        cx.spawn(async move |this, cx| {
            let (result, restart) = work.await;
            let _ = this.update(cx, |app, cx| {
                app.starting = false;
                if app.required() {
                    app.restart = restart;
                } else {
                    match result {
                        Ok((service, info, port)) => {
                            app.service = Some(service);
                            app.connection = info;
                            if !restoring && let Some(origin) = &app.settings.origin {
                                cx.open_url(&format!("{origin}/local?desktop={port}"));
                            }
                        }
                        Err(message) => {
                            app.restart = restart;
                            app.connection = message;
                            app.dependency = service::check();
                        }
                    }
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }

    fn update(&mut self, cx: &mut Context<Self>) {
        if self.installing || self.starting {
            return;
        }
        let Some(release) = self.settings.release.clone() else {
            self.check_release(cx);
            return;
        };
        if release.latest < self.local {
            return;
        }
        self.installing = true;
        self.release_note = "Downloading and verifying the companion and Engine CLI…".into();
        let work = cx
            .background_executor()
            .spawn(async move { install::install(&release) });
        cx.spawn(async move |this, cx| {
            let result = work.await;
            let _ = this.update(cx, |app, cx| {
                app.installing = false;
                let result = result.and_then(|update| {
                    use std::io::Write;

                    if let Some(mut service) = app.service.take() {
                        app.restart = Some(service.stop_for_update()?);
                    }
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
                    Err(message) => app.release_note = format!("Update failed: {message}"),
                }
                cx.notify();
            });
        })
        .detach();
        cx.notify();
    }
}

impl Render for Desktop {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let theme = cx.theme();
        let colors = theme.colors.clone();
        let font = theme.font_family.clone();
        let release = match &self.settings.release {
            Some(value) if self.required() => format!(
                "Update Engine Companion to {} or later to connect.",
                value.minimum
            ),
            Some(value) if value.latest > self.local => {
                format!("Desktop {} is available.", value.latest)
            }
            Some(_) => "Desktop is up to date.".into(),
            None => String::new(),
        };
        let (dep, dep_icon, dep_color) = match &self.dependency {
            Ok(version) => (
                format!("Engine CLI {version} · compatible"),
                IconName::CircleCheck,
                colors.success,
            ),
            Err(message) => (message.clone(), IconName::CircleAlert, colors.danger),
        };
        let can_edit = self.service.is_none() && !self.starting && !self.installing;
        if self.hosted_address.read(cx).is_disabled() == can_edit {
            self.hosted_address
                .update(cx, |input, cx| input.set_disabled(!can_edit, cx));
        }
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
                    .child("Hosted web app address")
                    .child(Input::new(&self.hosted_address)),
            )
            .child(
                div()
                    .flex()
                    .flex_col()
                    .gap_1()
                    .child("Engine library folder")
                    .child(div().text_color(colors.fg_muted).child(library)),
            );
        let mut actions = div().flex().flex_wrap().items_center().gap_2();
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
                            app.connection = "Connection settings saved.".into();
                            cx.notify();
                        }
                    },
                )));
        }
        if self.service.is_some() || (can_edit && !self.required() && self.dependency.is_ok()) {
            let pairing = if self.service.is_some() {
                Button::new("connect", "Disconnect")
            } else {
                let configured = self.library.is_some()
                    && hosted_origin(self.hosted_address.read(cx).text()).is_some();
                Button::new("connect", "Allow read-only pairing")
                    .icon(IconName::Shield)
                    .primary()
                    .disabled(!configured)
            };
            actions = actions.child(pairing.on_click(cx.listener(|app, _, _, cx| app.connect(cx))));
        }
        connection = connection.child(actions);
        if !self.connection.is_empty() {
            connection = connection.child(
                div()
                    .text_color(colors.fg_muted)
                    .child(self.connection.clone()),
            );
        }

        let update_actions = div()
            .flex()
            .flex_wrap()
            .gap_2()
            .child(
                Button::new(
                    "check",
                    if self.checking {
                        "Checking…"
                    } else {
                        "Check for updates"
                    },
                )
                .icon(IconName::RefreshCw)
                .disabled(self.checking)
                .on_click(cx.listener(|app, _, _, cx| app.check_release(cx))),
            )
            .when(self.dependency.is_ok(), |actions| {
                actions.child(release_link("View releases"))
            });
        let mut updates = section(&colors, IconName::Download, "Updates");
        if !release.is_empty() {
            let color = if self.required() {
                colors.danger
            } else {
                colors.fg_muted
            };
            updates = updates.child(div().text_color(color).child(release));
        }
        if self
            .settings
            .release
            .as_ref()
            .is_some_and(|r| r.latest > self.local || self.dependency.is_err())
        {
            updates = updates.child(
                div().child(
                    Button::new(
                        "install",
                        if self.installing {
                            "Installing update…"
                        } else {
                            "Update and restart"
                        },
                    )
                    .icon(IconName::Download)
                    .primary()
                    .disabled(self.installing || self.starting)
                    .on_click(cx.listener(|app, _, _, cx| app.update(cx))),
                ),
            );
        }
        let toggle_weekly = cx.listener(|app, enabled, _, cx| {
            app.settings.weekly = *enabled;
            app.save();
            if app.settings.due(now()) {
                app.check_release(cx);
            }
            cx.notify();
        });
        let updates = updates
            .child(
                Checkbox::new("weekly", self.settings.weekly)
                    .label("Check for updates weekly")
                    .on_change(move |enabled, window, cx| toggle_weekly(&enabled, window, cx)),
            )
            .child(update_actions)
            .when(!self.release_note.is_empty(), |updates| {
                updates.child(
                    div()
                        .text_color(colors.fg_muted)
                        .child(self.release_note.clone()),
                )
            });
        let content = div()
            .id("companion-settings")
            .size_full()
            .overflow_y_scroll()
            .font_family(font)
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
                    .child(
                        div()
                            .size_10()
                            .rounded_lg()
                            .flex()
                            .items_center()
                            .justify_center()
                            .bg(colors.accent)
                            .child(Icon::new(IconName::Music).color(colors.on_accent)),
                    )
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
                        SegmentedControl::new(
                            "theme",
                            match self.settings.appearance {
                                Appearance::Light => "light",
                                Appearance::Dark => "dark",
                            },
                        )
                        .size(ControlSize::Sm)
                        .segment("light", "Light", Some(IconName::Sun))
                        .segment("dark", "Dark", Some(IconName::Moon))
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
            .child(
                section(&colors, IconName::Settings, "Engine CLI")
                    .child(
                        div()
                            .flex()
                            .items_center()
                            .justify_between()
                            .gap_3()
                            .child(
                                div()
                                    .flex()
                                    .flex_1()
                                    .min_w_0()
                                    .items_center()
                                    .gap_2()
                                    .child(
                                        div()
                                            .flex_none()
                                            .child(Icon::new(dep_icon).color(dep_color)),
                                    )
                                    .child(div().min_w_0().text_color(colors.fg_muted).child(dep)),
                            )
                            .child(
                                div().flex_none().child(
                                    Button::new("dependency", "Recheck")
                                        .icon(IconName::RefreshCw)
                                        .on_click(cx.listener(|app, _, _, cx| {
                                            app.dependency = service::check();
                                            cx.notify();
                                        })),
                                ),
                            ),
                    )
                    .when(self.dependency.is_err(), |engine| {
                        engine.child(div().child(release_link("Get the companion package")))
                    }),
            )
            .child(updates);
        FocusScope::new(&self.focus)
            .root()
            .size_full()
            .child(content)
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
            light_palette.border_strong = rgb(0x909090).into();
            Theme::set_palette(Mode::Light, Some(light_palette), cx);
            let mut dark_palette = Palette::dark(false);
            dark_palette.border_strong = rgb(0x797979).into();
            dark_palette.border = dark_palette.border_strong;
            Theme::set_palette(Mode::Dark, Some(dark_palette), cx);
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
                        let _ = cx.update(|cx| cx.quit());
                    })
                    .detach();
                }
            })
            .detach();
            let bounds = Bounds::centered(None, size(px(620.), px(650.)), cx);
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
                                .label("Hosted web app address")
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
                            connection: String::new(),
                            checking: false,
                            starting: false,
                            service: None,
                            restart,
                            installing: false,
                            hosted_address,
                            library,
                        };
                        if app.restart.is_some() {
                            app.connect(cx);
                        }
                        if app.settings.due(now()) {
                            app.check_release(cx);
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
                                            app.check_release(cx);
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
    use super::hosted_origin;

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
