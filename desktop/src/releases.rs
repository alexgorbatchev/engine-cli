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

#[derive(Serialize, Deserialize)]
pub struct Settings {
    pub weekly: bool,
    pub checked: Option<u64>,
    pub release: Option<Release>,
    #[serde(default)]
    pub origin: Option<String>,
    #[serde(default)]
    pub library: Option<PathBuf>,
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            weekly: true,
            checked: None,
            release: None,
            origin: None,
            library: None,
        }
    }
}

impl Settings {
    pub fn due(&self, now: u64) -> bool {
        self.weekly
            && self
                .checked
                .is_none_or(|last| now < last || now - last >= WEEK)
    }

    pub fn load(path: &Path) -> io::Result<Self> {
        match fs::File::open(path) {
            Ok(file) => Ok(serde_json::from_reader(file)?),
            Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(Self::default()),
            Err(e) => Err(e),
        }
    }

    pub fn save(&self, path: &Path) -> io::Result<()> {
        let dir = path.parent().ok_or(io::ErrorKind::InvalidInput)?;
        fs::create_dir_all(dir)?;
        let file = tempfile::NamedTempFile::new_in(dir)?;
        serde_json::to_writer(file.as_file(), self)?;
        file.as_file().sync_all()?;
        file.persist(path)?;
        Ok(())
    }
}

#[derive(Clone, Serialize, Deserialize)]
pub struct Release {
    pub latest: Version,
    pub minimum: Version,
    #[serde(default)]
    pub platforms: BTreeMap<String, Package>,
    #[serde(default)]
    pub macos_sha256: Option<String>,
}

#[derive(Clone, Serialize, Deserialize)]
pub struct Package {
    pub desktop_sha256: String,
    pub engine_sha256: String,
}

impl Release {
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
        let release: Self = serde_json::from_str(&body).map_err(|e| e.to_string())?;
        if release.minimum > release.latest {
            return Err("Invalid release range".into());
        }
        Ok(release)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn macos_archive_checksum_is_optional_in_existing_release_feeds() {
        let current: Release = serde_json::from_str(include_str!("../releases.json")).unwrap();
        assert!(current.platforms.contains_key("linux-x86_64"));

        let mut feed = serde_json::to_value(current).unwrap();
        feed.as_object_mut().unwrap().remove("macos_sha256");
        let older: Release = serde_json::from_value(feed.clone()).unwrap();
        assert!(older.macos_sha256.is_none());

        let checksum = "ab".repeat(32);
        feed["macos_sha256"] = serde_json::json!(checksum);
        let universal: Release = serde_json::from_value(feed).unwrap();
        assert_eq!(universal.macos_sha256.as_ref(), Some(&checksum));
        assert!(universal.platforms.contains_key("linux-x86_64"));
    }

    #[test]
    fn weekly_preference_survives_restart() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("settings.json");
        let mut settings = Settings::load(&path).unwrap();
        assert!(settings.due(0));
        settings.checked = Some(100);
        assert!(!settings.due(99 + WEEK));
        assert!(settings.due(100 + WEEK));
        settings.weekly = false;
        settings.save(&path).unwrap();
        assert!(!Settings::load(&path).unwrap().due(101 + WEEK));
    }

    #[test]
    fn existing_update_settings_can_add_a_connection() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("settings.json");
        fs::write(&path, r#"{"weekly":false,"checked":0,"release":null}"#).unwrap();
        let mut settings = Settings::load(&path).unwrap();
        assert!(settings.origin.is_none());
        assert!(settings.library.is_none());
        settings.origin = Some("https://music.example.com".into());
        settings.library = Some(dir.path().join("Music Library"));
        settings.save(&path).unwrap();
        let saved = Settings::load(&path).unwrap();
        assert_eq!(saved.origin, settings.origin);
        assert_eq!(saved.library, settings.library);
        assert!(!saved.weekly);
    }
}
