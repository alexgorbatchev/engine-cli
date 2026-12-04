use gpui_screenshots::{CaptureOptions, Theme};
use std::process::Command;

pub(crate) fn pairing_code_has_contrast_in_both_themes() {
    let scratch = tempfile::tempdir().unwrap();
    for (theme, folder) in [(Theme::Light, "light"), (Theme::Dark, "dark")] {
        let output = scratch.path().join(folder);
        let mut options = CaptureOptions::new(&output);
        options.scenes.push("pairing".into());
        options.theme = Some(theme);
        super::runner().capture_headless(options).unwrap();

        // Sample the rendered digits and their background at the fixture size.
        let probe = Command::new("agent-snip")
            .args(["image", "probe"])
            .arg(output.join("pairing.png"))
            .args(["--box", "210,565,160,34", "--json"])
            .output()
            .expect("run agent-snip");
        assert!(
            probe.status.success(),
            "{}",
            String::from_utf8_lossy(&probe.stderr)
        );
        let sample: serde_json::Value = serde_json::from_slice(&probe.stdout).unwrap();
        let contrast = sample["contrast"].as_f64().expect("pairing code contrast");
        assert!(
            contrast >= 4.5,
            "{folder} pairing code contrast was {contrast:.2}:1"
        );
        println!("{folder} pairing code contrast: {contrast:.2}:1");
    }
}
