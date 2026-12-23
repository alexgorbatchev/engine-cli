use crate::releases::Release;
#[cfg(not(target_os = "macos"))]
use semver::Version;
use sha2::{Digest, Sha256};
#[cfg(not(target_os = "macos"))]
use std::path::PathBuf;
use std::{
    fs,
    io::{Read, Write},
    path::Path,
    time::Duration,
};

#[cfg(target_os = "macos")]
#[path = "install_macos.rs"]
mod macos;

#[cfg(target_os = "macos")]
pub use macos::Update;

#[cfg(not(target_os = "macos"))]
pub struct Update(PathBuf);

#[cfg(not(target_os = "macos"))]
impl Update {
    pub fn restart(self, launch: impl FnOnce(&Path) -> Result<(), String>) -> Result<(), String> {
        launch(&self.0)
    }
}

#[cfg(not(target_os = "macos"))]
pub fn runtime(version: &Version) -> Option<PathBuf> {
    Some(
        dirs::data_local_dir()?
            .join("engine-companion")
            .join("runtimes")
            .join(version.to_string())
            .join(format!("engine-cli{}", std::env::consts::EXE_SUFFIX)),
    )
}

#[cfg(not(target_os = "macos"))]
fn platform() -> String {
    format!("{}-{}", std::env::consts::OS, std::env::consts::ARCH)
}

fn download(url: &str, digest: &str, dir: &Path) -> Result<tempfile::NamedTempFile, String> {
    if digest.len() != 64 || !digest.bytes().all(|b| b.is_ascii_hexdigit()) {
        return Err("Invalid release checksum.".into());
    }
    let agent = ureq::Agent::config_builder()
        .timeout_global(Some(Duration::from_secs(120)))
        .build()
        .new_agent();
    let mut response = agent.get(url).call().map_err(|e| e.to_string())?;
    let mut source = response
        .body_mut()
        .with_config()
        .limit(256 * 1024 * 1024)
        .reader();
    let mut file = tempfile::NamedTempFile::new_in(dir).map_err(|e| e.to_string())?;
    let mut hash = Sha256::new();
    let mut buffer = [0u8; 65536];
    loop {
        let count = source.read(&mut buffer).map_err(|e| e.to_string())?;
        if count == 0 {
            break;
        }
        hash.update(&buffer[..count]);
        file.write_all(&buffer[..count])
            .map_err(|e| e.to_string())?;
    }
    if format!("{:x}", hash.finalize()) != digest.to_ascii_lowercase() {
        return Err("Download checksum mismatch.".into());
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        file.as_file()
            .set_permissions(fs::Permissions::from_mode(0o755))
            .map_err(|e| e.to_string())?;
    }
    file.as_file().sync_all().map_err(|e| e.to_string())?;
    Ok(file)
}

#[cfg(target_os = "macos")]
pub fn install(release: &Release) -> Result<Update, String> {
    macos::prepare(release)
}

#[cfg(not(target_os = "macos"))]
pub fn install(release: &Release) -> Result<Update, String> {
    let platform = platform();
    let package = release
        .platforms
        .get(&platform)
        .ok_or("No update package is available for this computer.")?;
    let engine =
        runtime(&release.latest).ok_or("Cannot locate the local application directory.")?;
    let dir = engine.parent().ok_or("Invalid runtime location.")?;
    fs::create_dir_all(dir).map_err(|e| e.to_string())?;
    let base = format!(
        "https://github.com/alexgorbatchev/engine-cli/releases/download/companion-v{}",
        release.latest
    );
    let suffix = std::env::consts::EXE_SUFFIX;
    let desktop = download(
        &format!("{base}/engine-companion-{platform}{suffix}"),
        &package.desktop_sha256,
        dir,
    )?;
    let cli = download(
        &format!("{base}/engine-cli-{platform}{suffix}"),
        &package.engine_sha256,
        dir,
    )?;
    // Staging the runtime under its release version leaves the running package intact.
    let cli = cli.into_temp_path();
    crate::service::verify_runtime(&cli)?;
    cli.persist(&engine).map_err(|e| e.to_string())?;
    let current = std::env::current_exe().map_err(|e| e.to_string())?;
    self_replace::self_replace(desktop.path()).map_err(|e| e.to_string())?;
    Ok(Update(current))
}
