use super::download;
use crate::releases::Release;
use std::{
    ffi::CString,
    fs, io,
    os::unix::ffi::OsStrExt as _,
    path::{Path, PathBuf},
    process::Command,
};

const COMPANION: &str = "Contents/MacOS/engine-companion";
const ENGINE: &str = "Contents/MacOS/engine-cli";

pub struct Update {
    installed: PathBuf,
    replacement: PathBuf,
    _staging: tempfile::TempDir,
}

pub fn prepare(release: &Release) -> Result<Update, String> {
    let package = release
        .macos_arm64
        .as_ref()
        .ok_or("No update package is available for this Mac.")?;
    let version = &package.latest;
    let current = std::env::current_exe().map_err(|e| e.to_string())?;
    let installed = current
        .ancestors()
        .nth(3)
        .filter(|path| {
            path.extension().is_some_and(|ext| ext == "app") && path.join(COMPANION) == current
        })
        .ok_or("Open the installed Engine Companion app to update it.")?;
    let parent = installed.parent().ok_or("Cannot find the app folder.")?;
    let staging = tempfile::tempdir_in(parent)
        .map_err(|e| format!("Cannot write to the app folder. Move Engine Companion to a writable Applications folder: {e}"))?;
    let filename = format!("engine-companion-v{version}-macos-arm64.dmg");
    let image = staging.path().join(&filename);
    download(
        &format!(
            "{}/download/companion-macos-v{version}/{filename}",
            crate::releases::PAGE
        ),
        &package.sha256,
        staging.path(),
    )?
    .persist(&image)
    .map_err(|e| e.to_string())?;
    let replacement = staging.path().join("Engine Companion.app");
    copy_from_image(&image, &staging.path().join("mounted"), &replacement)?;

    let mut identity = Command::new("/usr/bin/codesign");
    identity
        .args(["--display", "--requirements", "-"])
        .arg(installed);
    let output = checked_output(&mut identity)?;
    let requirement = String::from_utf8_lossy(&output.stderr)
        .lines()
        .find_map(|line| line.strip_prefix("designated => "))
        .or_else(|| {
            std::str::from_utf8(&output.stdout)
                .ok()?
                .lines()
                .find_map(|line| line.strip_prefix("designated => "))
        })
        .filter(|requirement| requirement.contains("anchor apple generic"))
        .ok_or("The installed app has no Developer ID signing requirement.")?
        .to_owned();

    checked_output(
        Command::new("/usr/bin/codesign")
            .args(["--verify", "--deep", "--strict"])
            .arg(&replacement),
    )?;
    let mut verify = Command::new("/usr/bin/codesign");
    verify
        .args(["--verify", "--strict"])
        .arg(format!("-R={requirement}"))
        .arg(&replacement);
    checked_output(&mut verify)?;
    let output = checked_output(Command::new(replacement.join(COMPANION)).arg("--version"))?;
    if String::from_utf8_lossy(&output.stdout).trim() != version.to_string() {
        return Err("The app bundle version does not match the release.".into());
    }
    crate::service::verify_runtime(&replacement.join(ENGINE))?;
    Ok(Update {
        installed: installed.to_path_buf(),
        replacement,
        _staging: staging,
    })
}

fn copy_from_image(image: &Path, mount: &Path, replacement: &Path) -> Result<(), String> {
    fs::create_dir(mount).map_err(|e| e.to_string())?;
    checked_output(
        Command::new("/usr/bin/hdiutil")
            .args([
                "attach",
                "-readonly",
                "-nobrowse",
                "-noautoopen",
                "-mountpoint",
            ])
            .arg(mount)
            .arg(image),
    )?;
    let app = mount.join("Engine Companion.app");
    let copied = if app
        .symlink_metadata()
        .is_ok_and(|metadata| metadata.is_dir())
    {
        checked_output(Command::new("/usr/bin/ditto").arg(app).arg(replacement))
    } else {
        Err("The disk image does not contain an app bundle.".into())
    };
    let detached = checked_output(Command::new("/usr/bin/hdiutil").arg("detach").arg(mount));
    copied.and(detached).map(|_| ())
}

impl Update {
    pub fn restart(self, launch: impl FnOnce(&Path) -> Result<(), String>) -> Result<(), String> {
        swap(&self.installed, &self.replacement).map_err(|e| e.to_string())?;
        if let Err(error) = launch(&self.installed.join(COMPANION)) {
            if let Err(rollback) = swap(&self.installed, &self.replacement) {
                let backup = self._staging.keep();
                return Err(format!(
                    "{error}. Could not restore the previous app: {rollback}. Backup: {}",
                    backup.display()
                ));
            }
            return Err(error);
        }
        Ok(())
    }
}

fn checked_output(command: &mut Command) -> Result<std::process::Output, String> {
    let output = command.output().map_err(|e| e.to_string())?;
    if !output.status.success() {
        return Err(format!(
            "{:?}: {}",
            command.get_program(),
            String::from_utf8_lossy(&output.stderr).trim()
        ));
    }
    Ok(output)
}

fn swap(installed: &Path, replacement: &Path) -> io::Result<()> {
    let installed = CString::new(installed.as_os_str().as_bytes())?;
    let replacement = CString::new(replacement.as_os_str().as_bytes())?;
    // The paths are NUL-terminated and live for the call. Both are on the same volume.
    let result = unsafe {
        libc::renameatx_np(
            libc::AT_FDCWD,
            installed.as_ptr(),
            libc::AT_FDCWD,
            replacement.as_ptr(),
            libc::RENAME_SWAP,
        )
    };
    if result == 0 {
        Ok(())
    } else {
        Err(io::Error::last_os_error())
    }
}
