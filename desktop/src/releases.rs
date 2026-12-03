use semver::Version;
use serde::{Deserialize, Serialize};
use std::{
    collections::BTreeMap,
    fs, io,
    path::{Path, PathBuf},
    time::Duration,
};

pub const PAGE: &str = "https://github.com/alexgorbatchev/engine-cli/releases";
const FEED: &str =
    "https://raw.githubusercontent.com/alexgorbatchev/engine-cli/main/desktop/releases.json";
pub const WEEK: u64 = 7 * 24 * 3600;
const SETTINGS_FILE: &str = "engine-companion/settings.json";

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Appearance {
    #[default]
    Light,
    Dark,
}

#[derive(Serialize, Deserialize)]
pub struct Settings {
    pub weekly: bool,
    pub checked: Option<u64>,
    pub release: Option<Release>,
    #[serde(default)]
    pub origin: Option<String>,
    #[serde(default)]
    pub library: Option<PathBuf>,
    #[serde(default)]
    pub appearance: Appearance,
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            weekly: true,
            checked: None,
            release: None,
            origin: None,
            library: None,
            appearance: Appearance::default(),
        }
    }
}

impl Settings {
    pub fn path() -> Option<PathBuf> {
        let state = std::env::var_os("XDG_STATE_HOME").map(PathBuf::from);
        Self::path_from(state.as_deref(), dirs::home_dir().as_deref())
    }

    fn path_from(state: Option<&Path>, home: Option<&Path>) -> Option<PathBuf> {
        if let Some(state) = state.filter(|path| path.is_absolute()) {
            return Some(state.join(SETTINGS_FILE));
        }
        home.map(|path| path.join(".local/state").join(SETTINGS_FILE))
    }

    pub fn load_from_disk(path: &Path) -> io::Result<Self> {
        let previous = dirs::config_dir().map(|dir| dir.join(SETTINGS_FILE));
        Self::load(path, previous.as_deref())
    }

    pub fn due(&self, now: u64) -> bool {
        self.weekly
            && self
                .checked
                .is_none_or(|last| now < last || now - last >= WEEK)
    }

    fn read(path: &Path) -> io::Result<Option<Self>> {
        match fs::File::open(path) {
            Ok(file) => Ok(Some(serde_json::from_reader(file)?)),
            Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(None),
            Err(e) => Err(e),
        }
    }

    fn load(path: &Path, previous: Option<&Path>) -> io::Result<Self> {
        if let Some(settings) = Self::read(path)? {
            return Ok(settings);
        }
        if let Some(previous) = previous.filter(|previous| *previous != path)
            && let Some(settings) = Self::read(previous)?
        {
            let file = settings.stage(path)?;
            return match file.persist_noclobber(path) {
                Ok(_) => Ok(settings),
                Err(error) if error.error.kind() == io::ErrorKind::AlreadyExists => {
                    Self::read(path)?.ok_or_else(|| io::ErrorKind::NotFound.into())
                }
                Err(error) => Err(error.into()),
            };
        }
        Ok(Self::default())
    }

    pub fn save(&self, path: &Path) -> io::Result<()> {
        self.stage(path)?.persist(path)?;
        Ok(())
    }

    fn stage(&self, path: &Path) -> io::Result<tempfile::NamedTempFile> {
        let dir = path.parent().ok_or(io::ErrorKind::InvalidInput)?;
        fs::create_dir_all(dir)?;
        let file = tempfile::NamedTempFile::new_in(dir)?;
        serde_json::to_writer(file.as_file(), self)?;
        file.as_file().sync_all()?;
        Ok(file)
    }
}

#[derive(Clone, Serialize, Deserialize)]
pub struct Release {
    pub latest: Version,
    pub minimum: Version,
    #[serde(default)]
    pub platforms: BTreeMap<String, Package>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub macos_arm64: Option<MacRelease>,
}

#[derive(Clone, Serialize, Deserialize)]
pub struct MacRelease {
    pub latest: Version,
    pub minimum: Version,
    pub sha256: String,
}

#[derive(Clone, Serialize, Deserialize)]
pub struct Package {
    pub desktop_sha256: String,
    pub engine_sha256: String,
}

impl Release {
    pub fn versions_for_host(&self) -> Option<(&Version, &Version)> {
        #[cfg(not(target_os = "macos"))]
        return Some((&self.latest, &self.minimum));

        #[cfg(all(target_os = "macos", target_arch = "aarch64"))]
        return self
            .macos_arm64
            .as_ref()
            .map(|release| (&release.latest, &release.minimum));

        #[cfg(all(target_os = "macos", not(target_arch = "aarch64")))]
        return None;
    }

    pub fn fetch() -> Result<Self, String> {
        let config = ureq::Agent::config_builder()
            .timeout_global(Some(Duration::from_secs(12)))
            .build();
        let mut response = config
            .new_agent()
            .get(FEED)
            .call()
            .map_err(|e| e.to_string())?;
        let body = response
            .body_mut()
            .with_config()
            .limit(16_384)
            .read_to_string()
            .map_err(|e| e.to_string())?;
        Self::parse_feed(&body)
    }

    fn parse_feed(body: &str) -> Result<Self, String> {
        let release: Self = serde_json::from_str(body).map_err(|e| e.to_string())?;
        if release.minimum > release.latest
            || release
                .macos_arm64
                .as_ref()
                .is_some_and(|mac| mac.minimum > mac.latest)
        {
            return Err("Invalid release range".into());
        }
        Ok(release)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn macos_release_is_optional_and_has_its_own_version_range() {
        let current = Release::parse_feed(include_str!("../releases.json")).unwrap();
        assert!(current.platforms.contains_key("linux-x86_64"));

        let mut feed = serde_json::to_value(current).unwrap();
        feed.as_object_mut().unwrap().remove("macos_arm64");
        let older: Release = serde_json::from_value(feed.clone()).unwrap();
        assert!(older.macos_arm64.is_none());

        let checksum = "ab".repeat(32);
        feed["macos_arm64"] = serde_json::json!({
            "latest": "2.0.0", "minimum": "1.1.0", "sha256": checksum
        });
        let release = Release::parse_feed(&feed.to_string()).unwrap();
        let mac = release.macos_arm64.unwrap();
        assert_eq!(mac.sha256, checksum);
        assert_eq!(mac.latest, Version::new(2, 0, 0));
        assert!(release.platforms.contains_key("linux-x86_64"));
        feed["macos_arm64"]["minimum"] = serde_json::json!("2.0.1");
        assert!(Release::parse_feed(&feed.to_string()).is_err());
    }

    #[test]
    fn weekly_preference_survives_restart() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("settings.json");
        let mut settings = Settings::load(&path, None).unwrap();
        assert!(settings.due(0));
        settings.checked = Some(100);
        assert!(!settings.due(99 + WEEK));
        assert!(settings.due(100 + WEEK));
        settings.weekly = false;
        settings.save(&path).unwrap();
        assert!(!Settings::load(&path, None).unwrap().due(101 + WEEK));
    }

    #[test]
    fn existing_update_settings_can_add_a_connection() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("settings.json");
        fs::write(&path, r#"{"weekly":false,"checked":0,"release":null}"#).unwrap();
        let mut settings = Settings::load(&path, None).unwrap();
        assert_eq!(settings.appearance, Appearance::Light);
        assert!(settings.origin.is_none());
        assert!(settings.library.is_none());
        settings.origin = Some("https://music.example.com".into());
        settings.library = Some(dir.path().join("Music Library"));
        settings.save(&path).unwrap();
        let saved = Settings::load(&path, None).unwrap();
        assert_eq!(saved.origin, settings.origin);
        assert_eq!(saved.library, settings.library);
        assert!(!saved.weekly);
    }

    #[test]
    fn state_home_follows_engine_cli_path_rules() {
        let dir = tempfile::tempdir().unwrap();
        let home = dir.path().join("home");
        let state = dir.path().join("state");
        assert_eq!(
            Settings::path_from(Some(&state), None),
            Some(state.join(SETTINGS_FILE))
        );
        for state in [None, Some(Path::new("relative")), Some(Path::new(""))] {
            assert_eq!(
                Settings::path_from(state, Some(&home)),
                Some(home.join(".local/state").join(SETTINGS_FILE))
            );
        }
    }

    #[test]
    fn migration_preserves_connection_and_theme_changes_survive_restart() {
        let dir = tempfile::tempdir().unwrap();
        let previous = dir.path().join("old/settings.json");
        let path = dir.path().join("new/settings.json");
        let original = Settings {
            origin: Some("https://music.example.com".into()),
            library: Some(dir.path().join("Music Library")),
            weekly: false,
            checked: Some(120),
            ..Settings::default()
        };
        original.save(&previous).unwrap();
        let mut settings = Settings::load(&path, Some(&previous)).unwrap();
        assert!(path.is_file());
        assert_eq!(settings.origin, original.origin);
        assert_eq!(settings.library, original.library);
        assert_eq!(settings.checked, original.checked);
        assert!(!settings.weekly);

        settings.appearance = Appearance::Dark;
        settings.save(&path).unwrap();
        let restarted = Settings::load(&path, Some(&previous)).unwrap();
        assert_eq!(restarted.appearance, Appearance::Dark);
        assert_eq!(restarted.origin, original.origin);
        assert_eq!(restarted.library, original.library);
        assert!(previous.is_file());
    }
}
