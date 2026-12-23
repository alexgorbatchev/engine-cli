#[cfg(not(target_os = "macos"))]
use companion::install;
use companion::{releases, service};

// Compile the production views in this development-only target so scenes can
// seed private view state without adding screenshot entry points to the app.
#[allow(dead_code)]
#[cfg_attr(
    test,
    allow(
        unused_imports,
        reason = "This harnessless target does not run the app's unit tests"
    )
)]
mod companion {
    include!("../src/main.rs");

    use gpui_screenshots::{Runner, Scene};

    fn appearance_for(mode: Mode) -> Appearance {
        match mode {
            Mode::Light => Appearance::Light,
            Mode::Dark => Appearance::Dark,
        }
    }

    #[derive(Clone, Copy, PartialEq)]
    enum State {
        Settings,
        Pairing { allow_edits: bool },
        Approved,
        Revoked,
    }

    /// Holds the connected state open without serving anything.
    fn idle_service() -> SharedService {
        use std::process::{Command, Stdio};
        let child = Command::new("cat")
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .expect("start fixture service");
        let control = service::Control::attach(child).expect("attach fixture service");
        Arc::new(Mutex::new(service::Service::attach(
            control,
            "https://music.example.com",
        )))
    }

    fn browsers() -> Vec<service::Browser> {
        let expires = |minutes| chrono::Utc::now() + chrono::Duration::minutes(minutes);
        serde_json::from_value(serde_json::json!([
            {"id": "one", "browser": "Firefox", "allow_edits": false, "expires_at": expires(35)},
            {"id": "two", "browser": "Chrome", "allow_edits": true, "expires_at": expires(12 * 60)},
        ]))
        .expect("fixture browsers")
    }

    fn fixture(
        scratch: &tempfile::TempDir,
        window: &mut Window,
        cx: &mut Context<Desktop>,
        state: State,
    ) -> Desktop {
        let connected = state != State::Settings;
        let pairing = match state {
            State::Pairing { allow_edits } => Some(allow_edits),
            _ => None,
        };
        let mut remote = remote::Panel::default();
        remote.view = remote::View::Off;
        let focus = cx.focus_handle();
        window.focus(&focus, cx);
        let hosted_address = cx.new(|cx| {
            let mut input = TextInput::new(window, cx).label("Web app address");
            input.set_text("https://music.example.com", cx);
            input
        });
        Desktop {
            focus,
            path: scratch.path().join("settings.json"),
            settings: Settings {
                weekly: false,
                appearance: appearance_for(cx.theme().mode()),
                // Connecting saves these first.
                origin: connected.then(|| "https://music.example.com".into()),
                library: connected.then(|| PathBuf::from("/Example/Engine Library")),
                ..Settings::default()
            },
            local: Version::parse(VERSION).expect("package version"),
            dependency: Ok("1.0.0".into()),
            release_note: String::new(),
            update_fallback: false,
            connection: if state == State::Revoked {
                "Firefox no longer has access.".into()
            } else {
                String::new()
            },
            checking: false,
            starting: false,
            service: connected.then(idle_service),
            testing_connection: false,
            browsers: if matches!(state, State::Approved) {
                browsers()
            } else {
                Vec::new()
            },
            browser_labels: Vec::new(),
            allow_edits: pairing.unwrap_or_default(),
            inviting: false,
            pairing: pairing.map(|allow_edits| PairingPrompt {
                code: "123 456".into(),
                browser_url: "https://music.example.com/local".into(),
                allow_edits,
                issued: Instant::now(),
                copied: None,
            }),
            pairing_open: pairing.is_some(),
            fitted_height: Rc::default(),
            restart: None,
            installing: false,
            hosted_address,
            library: Some(PathBuf::from("/Example/Engine Library")),
            remote,
        }
    }

    fn scene(name: &'static str, state: State) -> Scene<tempfile::TempDir, Desktop> {
        Scene::new(name)
            .size(580.0, 800.0)
            .light()
            .view(move |scratch, window, cx| cx.new(|cx| fixture(scratch, window, cx, state)))
    }

    fn remote_scene(
        name: &'static str,
        seed: fn(&mut remote::Panel),
    ) -> Scene<tempfile::TempDir, Desktop> {
        Scene::new(name)
            .size(580.0, 960.0)
            .light()
            .view(move |scratch, window, cx| {
                cx.new(|cx| {
                    let mut app = fixture(scratch, window, cx, State::Settings);
                    app.settings.origin = Some("https://music.example.com".into());
                    app.settings.library = app.library.clone();
                    app.remote.selected = Some(("a".into(), "Engine Library".into()));
                    seed(&mut app.remote);
                    app
                })
            })
    }

    fn example_account() -> remote::Account {
        remote::Account {
            id: "a".into(),
            name: "Avery Example".into(),
            email: "avery@example.com".into(),
            email_verified: false,
            provider: "id.example.com".into(),
        }
    }

    fn remote_on(panel: &mut remote::Panel, reachable: bool) {
        panel.view = remote::View::On {
            name: "Studio laptop".into(),
            account: Some(example_account()),
            libraries: vec![remote::Library {
                key: "a".into(),
                name: "Engine Library".into(),
                allow_edits: false,
            }],
            reachable,
        };
    }

    fn runner() -> Runner<tempfile::TempDir, Desktop> {
        let runner = Runner::<_, Desktop>::with_setup("engine-companion-screenshots", |_| {
            Ok(tempfile::tempdir()?)
        })
        .assets(Assets)
        .init(|cx| {
            initialize_ui(cx);
            Ok(())
        })
        .on_appearance(|appearance, cx| {
            apply_appearance(appearance_for(appearance.into()), cx);
        })
        .before_capture(|driver, _| {
            driver.update_view(|app, _, cx| {
                app.settings.appearance = appearance_for(cx.theme().mode());
                cx.notify();
            })?;
            driver.settle()?;
            // Ely's entry animations use wall time. Capture the settled frame.
            driver.sleep(ely_core::motion::BASE);
            driver.settle()
        })
        .scene(scene("settings", State::Settings))
        .scene(scene("pairing", State::Pairing { allow_edits: false }))
        .scene(scene(
            "pairing-ratings",
            State::Pairing { allow_edits: true },
        ))
        .scene(scene("browsers", State::Approved))
        .scene(scene("revoked", State::Revoked));
        if !remote::ENABLED {
            return runner;
        }
        runner
            .scene(remote_scene("remote-off", |_| {}))
            .scene(remote_scene("remote-code", |panel| {
                panel.view = remote::View::Code {
                    code: "ABCD 1234".into(),
                    browser_url: "https://music.example.com/remote/enroll".into(),
                    copied: false,
                };
            }))
            .scene(remote_scene("remote-approve", |panel| {
                panel.view = remote::View::Approve(example_account());
            }))
            .scene(remote_scene("remote-on", |panel| remote_on(panel, true)))
            .scene(remote_scene("remote-offline", |panel| {
                remote_on(panel, false);
            }))
            .scene(remote_scene("remote-turn-off", |panel| {
                remote_on(panel, true);
                panel.confirming_removal = true;
            }))
            .scene(remote_scene("remote-removed", |panel| {
                panel.note = "This laptop was removed from the account, so your other devices can no longer use it. Turn on remote access to add it again.".into();
            }))
    }

    #[cfg(not(test))]
    pub(super) fn screenshots() -> Result<(), Box<dyn std::error::Error>> {
        runner().run()?;
        Ok(())
    }

    #[cfg(test)]
    pub(super) mod screenshot_tests {
        include!("screenshots/tests.rs");
    }
}

#[cfg(not(test))]
fn main() -> Result<(), Box<dyn std::error::Error>> {
    companion::screenshots()
}

#[cfg(test)]
fn main() {
    // Run on the OS main thread for AppKit. Ordinary test runs need no GPU.
    if std::env::args().any(|arg| arg == "--verify-contrast") {
        companion::screenshot_tests::pairing_code_has_contrast_in_both_themes();
    }
}
