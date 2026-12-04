use companion::{install, releases, service};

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

    fn fixture(
        scratch: &tempfile::TempDir,
        window: &mut Window,
        cx: &mut Context<Desktop>,
        show_pairing: bool,
    ) -> Desktop {
        let focus = cx.focus_handle();
        window.focus(&focus, cx);
        let hosted_address = cx.new(|cx| {
            let mut input = TextInput::new(window, cx).label("Hosted web app address");
            input.set_text("https://music.example.com", cx);
            input
        });
        Desktop {
            focus,
            path: scratch.path().join("settings.json"),
            settings: Settings {
                weekly: false,
                appearance: appearance_for(cx.theme().mode()),
                ..Settings::default()
            },
            local: Version::parse(VERSION).expect("package version"),
            dependency: Ok("1.0.0".into()),
            release_note: String::new(),
            update_fallback: false,
            connection: String::new(),
            checking: false,
            starting: false,
            service: None,
            testing_connection: false,
            pairing: show_pairing.then(|| PairingPrompt {
                code: "123 456".into(),
                browser_url: "https://music.example.com/local".into(),
                copied: false,
            }),
            pairing_open: show_pairing,
            fitted_height: Rc::default(),
            restart: None,
            installing: false,
            hosted_address,
            library: Some(PathBuf::from("/Example/Engine Library")),
        }
    }

    fn runner() -> Runner<tempfile::TempDir, Desktop> {
        Runner::<_, Desktop>::with_setup("engine-companion-screenshots", |_| {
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
        .scene(
            Scene::new("settings")
                .size(580.0, 540.0)
                .light()
                .view(|scratch, window, cx| cx.new(|cx| fixture(scratch, window, cx, false))),
        )
        .scene(
            Scene::new("pairing")
                .size(580.0, 540.0)
                .light()
                .view(|scratch, window, cx| cx.new(|cx| fixture(scratch, window, cx, true))),
        )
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
