mod install;
mod releases;
mod service;

use gpui::{
    App, Application, Bounds, Context, Entity, PathPromptOptions, Window, WindowBounds,
    WindowOptions, div, prelude::*, px, rgb, size,
};
use gpui_component::{
    Root, Theme,
    input::{Input, InputState},
};
use releases::{Release, Settings};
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
    hosted_address: Entity<InputState>,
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
        let Some(origin) = hosted_origin(&self.hosted_address.read(cx).value()) else {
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
        let dep = match &self.dependency {
            Ok(version) => format!("Engine CLI {version} · compatible"),
            Err(message) => message.clone(),
        };
        let mut view = div()
            .id("companion-settings")
            .size_full()
            .overflow_y_scroll()
            .font_family("JetBrains Mono")
            .bg(rgb(0xf5f5f7))
            .text_color(rgb(0x202124))
            .flex()
            .flex_col()
            .p_5()
            .gap_2()
            .child(div().text_xl().child(format!("Engine Companion {VERSION}")))
            .child(dep);
        let button = |id, label: String| {
            div()
                .id(id)
                .px_3()
                .py_1()
                .rounded_md()
                .bg(rgb(0xffffff))
                .cursor_pointer()
                .child(label)
        };
        view = view.child(
            button("dependency", "Recheck Engine CLI".into()).on_click(cx.listener(
                |app, _, _, cx| {
                    app.dependency = service::check();
                    cx.notify();
                },
            )),
        );
        let can_edit = self.service.is_none() && !self.starting && !self.installing;
        view = view
            .child("Hosted web app address")
            .child(Input::new(&self.hosted_address).disabled(!can_edit))
            .child("Engine library folder")
            .child(self.library.as_ref().map_or_else(
                || "No folder selected".into(),
                |path| path.display().to_string(),
            ));
        if can_edit {
            view = view
                .child(
                    button("library", "Choose library folder…".into())
                        .on_click(cx.listener(|app, _, _, cx| app.choose_library(cx))),
                )
                .child(
                    button("save", "Save connection settings".into()).on_click(cx.listener(
                        |app, _, _, cx| {
                            if app.save_connection(cx) {
                                app.connection = "Connection settings saved.".into();
                                cx.notify();
                            }
                        },
                    )),
                );
        }
        if self.service.is_some() || (can_edit && !self.required() && self.dependency.is_ok()) {
            let pairing = if self.service.is_some() {
                button("connect", "Disconnect".into())
            } else {
                button("connect", "Allow read-only pairing".into())
                    .bg(rgb(0x176438))
                    .text_color(rgb(0xffffff))
            };
            view = view.child(pairing.on_click(cx.listener(|app, _, _, cx| app.connect(cx))));
        }
        if !self.connection.is_empty() {
            view = view.child(self.connection.clone());
        }
        if !release.is_empty() {
            view = view.child(release);
        }
        if self
            .settings
            .release
            .as_ref()
            .is_some_and(|r| r.latest > self.local || self.dependency.is_err())
        {
            view = view.child(
                button(
                    "install",
                    if self.installing {
                        "Installing update…"
                    } else {
                        "Update and restart"
                    }
                    .into(),
                )
                .bg(rgb(0x176438))
                .text_color(rgb(0xffffff))
                .on_click(cx.listener(|app, _, _, cx| app.update(cx))),
            );
        }
        view.child(
            button(
                "weekly",
                format!(
                    "Weekly update checks: {}",
                    if self.settings.weekly { "On" } else { "Off" }
                ),
            )
            .on_click(cx.listener(|app, _, _, cx| {
                app.settings.weekly = !app.settings.weekly;
                app.save();
                if app.settings.due(now()) {
                    app.check_release(cx);
                }
                cx.notify();
            })),
        )
        .child(
            button(
                "check",
                if self.checking {
                    "Checking…"
                } else {
                    "Check for updates now"
                }
                .into(),
            )
            .on_click(cx.listener(|app, _, _, cx| app.check_release(cx))),
        )
        .child(
            button("download", "View releases".into())
                .on_click(|_, _, cx| cx.open_url(releases::PAGE)),
        )
        .child(self.release_note.clone())
    }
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
    Application::new().run(move |cx: &mut App| {
        if let Err(error) = cx
            .text_system()
            .add_fonts(vec![Cow::Borrowed(include_bytes!(
                "../assets/JetBrainsMono.ttf"
            ))])
        {
            eprintln!("Could not load JetBrains Mono: {error}");
        }
        gpui_component::init(cx);
        let theme = Theme::global_mut(cx);
        theme.font_family = "JetBrains Mono".into();
        theme.mono_font_family = "JetBrains Mono".into();
        cx.on_window_closed(|cx| {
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
                let desktop = cx.new(|cx| {
                    let path = dirs::config_dir()
                        .expect("user config directory")
                        .join("engine-companion/settings.json");
                    let (settings, release_note) = match Settings::load(&path) {
                        Ok(settings) => (settings, String::new()),
                        Err(_) => (
                            Settings {
                                weekly: false,
                                ..Settings::default()
                            },
                            "Update settings could not be read. Check for updates to restore them."
                                .into(),
                        ),
                    };
                    let library = library.or_else(|| settings.library.clone());
                    let origin = origin.or_else(|| settings.origin.clone());
                    let hosted_address = cx.new(|cx| {
                        InputState::new(window, cx)
                            .placeholder("https://music.example.com")
                            .default_value(origin.unwrap_or_default())
                    });
                    let mut app = Desktop {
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
                });
                cx.new(|cx| Root::new(desktop, window, cx))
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
