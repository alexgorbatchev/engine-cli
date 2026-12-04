pub(crate) mod install;
pub(crate) mod releases;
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
    App, Bounds, ClipboardItem, Context, Entity, FocusHandle, Image, ImageFormat,
    PathPromptOptions, Pixels, Window, WindowAppearance, WindowBounds, WindowOptions, div, img,
    prelude::*, px, rgb, size,
};
use releases::{Appearance, Release, Settings};
use semver::Version;
use std::{
    borrow::Cow,
    cell::Cell,
    path::PathBuf,
    rc::Rc,
    sync::{Arc, LazyLock},
    time::{Duration, SystemTime, UNIX_EPOCH},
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

struct PairingPrompt {
    code: String,
    browser_url: String,
    copied: bool,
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
    service: Option<service::Service>,
    testing_connection: bool,
    pairing: Option<PairingPrompt>,
    pairing_open: bool,
    fitted_height: Rc<Cell<Option<Pixels>>>,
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
                    if let Some(mut service) = app.service.take()
                        && !app.testing_connection
                    {
                        match service.stop_for_update() {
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

    fn connect(&mut self, test: bool, cx: &mut Context<Self>) {
        if self.service.take().is_some() {
            self.testing_connection = false;
            self.pairing = None;
            self.pairing_open = false;
            self.connection.clear();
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
        let (origin, library) = if test {
            (
                hosted_origin(self.hosted_address.read(cx).text()),
                self.library.clone(),
            )
        } else {
            if !self.save_connection(cx) {
                return;
            }
            (self.settings.origin.clone(), self.settings.library.clone())
        };
        let (Some(origin), Some(library)) = (origin, library) else {
            return;
        };
        self.starting = true;
        let restart = if test { None } else { self.restart.take() };
        let work = cx.background_executor().spawn(async move {
            let result = service::start(&origin, &library, restart.as_ref());
            (result, restart, origin)
        });
        cx.spawn(async move |this, cx| {
            let (result, restart, origin) = work.await;
            let _ = this.update(cx, |app, cx| {
                app.starting = false;
                if app.required() {
                    if !test {
                        app.restart = restart;
                    }
                } else {
                    match result {
                        Ok((service, code, port)) => {
                            app.service = Some(service);
                            app.testing_connection = test;
                            app.pairing = code.map(|code| {
                                let fragment = url::form_urlencoded::Serializer::new(String::new())
                                    .append_pair("code", &code)
                                    .finish();
                                PairingPrompt {
                                    code,
                                    browser_url: format!(
                                        "{origin}/local?desktop={port}#{fragment}"
                                    ),
                                    copied: false,
                                }
                            });
                            app.pairing_open = app.pairing.is_some();
                            app.connection = if test {
                                "Connection test is running."
                            } else if app.pairing_open {
                                "Read-only pairing is open."
                            } else {
                                "Browser connection restored."
                            }
                            .into();
                        }
                        Err(message) => {
                            if !test {
                                app.restart = restart;
                            }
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

    fn pairing_dialog(&self, cx: &mut Context<Self>) -> Option<Dialog> {
        let prompt = self.pairing.as_ref().filter(|_| self.pairing_open)?;
        let close = cx.listener(|app, _: &(), _, cx| {
            app.pairing_open = false;
            cx.notify();
        });
        let copy = cx.listener(|app, _, _, cx| {
            if let Some(prompt) = &mut app.pairing {
                cx.write_to_clipboard(ClipboardItem::new_string(prompt.code.clone()));
                prompt.copied = true;
                cx.notify();
            }
        });
        let browser_url = prompt.browser_url.clone();
        let colors = cx.theme().colors.clone();
        Some(
            Dialog::new(
                "pair-browser",
                if self.testing_connection {
                    "Test the connection"
                } else {
                    "Pair this browser"
                },
                move |window, cx| close(&(), window, cx),
            )
            .detail(
                "Open the web app on this device and select Connect. This code expires in five minutes.",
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
                    .child(
                        Button::new(
                            "copy-pairing-code",
                            if prompt.copied { "Copied" } else { "Copy code" },
                        )
                        .icon(if prompt.copied {
                            IconName::Check
                        } else {
                            IconName::Copy
                        })
                        .on_click(copy),
                    ),
            )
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

                    if let Some(mut service) = app.service.take()
                        && !app.testing_connection
                    {
                        app.restart = Some(service.stop_for_update()?);
                    }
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

fn update_needed(local: &Version, available: &Version, dependency_compatible: bool) -> bool {
    available > local || (available == local && !dependency_compatible)
}

impl Render for Desktop {
    fn render(&mut self, _: &mut Window, cx: &mut Context<Self>) -> impl IntoElement {
        let theme = cx.theme();
        let colors = theme.colors.clone();
        let font = theme.font_family.clone();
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
                            app.connection = "Connection settings saved.".into();
                            cx.notify();
                        }
                    },
                )));
        }
        if self.service.is_some() || (can_edit && !self.required() && self.dependency.is_ok()) {
            if self.service.is_some() {
                actions = actions
                    .when(self.pairing.is_some(), |actions| {
                        actions.child(
                            Button::new("show-pairing-code", "Show pairing code").on_click(
                                cx.listener(|app, _, _, cx| {
                                    app.pairing_open = true;
                                    if let Some(prompt) = &mut app.pairing {
                                        prompt.copied = false;
                                    }
                                    cx.notify();
                                }),
                            ),
                        )
                    })
                    .child(
                        Button::new(
                            "connect",
                            if self.testing_connection {
                                "End test"
                            } else {
                                "Disconnect"
                            },
                        )
                        .on_click(cx.listener(|app, _, _, cx| app.connect(false, cx))),
                    );
            } else {
                let configured = self.library.is_some()
                    && hosted_origin(self.hosted_address.read(cx).text()).is_some();
                actions = actions
                    .child(
                        Button::new("test", "Test connection")
                            .disabled(!configured || self.checking)
                            .on_click(cx.listener(|app, _, _, cx| app.connect(true, cx))),
                    )
                    .child(
                        Button::new("connect", "Allow read-only pairing")
                            .icon(IconName::Shield)
                            .primary()
                            .disabled(!configured || self.checking)
                            .on_click(cx.listener(|app, _, _, cx| app.connect(false, cx))),
                    );
            }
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
            .child(settings)
            .children(self.pairing_dialog(cx))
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
    light_palette.border_strong = rgb(0x909090).into();
    Theme::set_palette(Mode::Light, Some(light_palette), cx);
    let mut dark_palette = Palette::dark(false);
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
            let bounds = Bounds::centered(None, size(px(580.), px(420.)), cx);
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
                            update_fallback: false,
                            connection: String::new(),
                            checking: false,
                            starting: false,
                            service: None,
                            testing_connection: false,
                            pairing: None,
                            pairing_open: false,
                            fitted_height: Rc::default(),
                            restart,
                            installing: false,
                            hosted_address,
                            library,
                        };
                        if app.restart.is_some() {
                            app.connect(false, cx);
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
    use super::{hosted_origin, update_needed};
    use semver::Version;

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
