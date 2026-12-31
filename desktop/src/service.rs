use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use std::{
    ffi::OsString,
    io::{BufRead, BufReader, Write},
    path::{Path, PathBuf},
    process::{Child, ChildStdout, Command, Stdio},
};

const PROTOCOL: u32 = 1;

pub fn executable() -> PathBuf {
    #[cfg(not(target_os = "macos"))]
    if let Ok(version) = semver::Version::parse(env!("CARGO_PKG_VERSION"))
        && let Some(path) = crate::install::runtime(&version)
        && path.is_file()
    {
        return path;
    }
    let filename = format!("engine-cli{}", std::env::consts::EXE_SUFFIX);
    let adjacent = std::env::current_exe()
        .ok()
        .and_then(|path| path.parent().map(|dir| dir.join(&filename)));
    adjacent
        .filter(|path| path.is_file())
        .unwrap_or_else(|| PathBuf::from(filename))
}

#[derive(Deserialize)]
struct Probe {
    engine_version: String,
    protocol: u32,
}

pub fn check() -> Result<String, String> {
    compatible_runtime(&executable()).map(|probe| probe.engine_version)
}

pub(crate) fn verify_runtime(path: &Path) -> Result<(), String> {
    compatible_runtime(path).map(|_| ())
}

fn compatible_runtime(path: &Path) -> Result<Probe, String> {
    let probe = probe(path)?;
    if probe.protocol != PROTOCOL {
        return Err(format!(
            "Install Engine CLI with companion protocol {PROTOCOL}, then check again."
        ));
    }
    Ok(probe)
}

fn probe(path: &Path) -> Result<Probe, String> {
    let output = Command::new(path)
        .args(["api", "companion", "version"])
        .output()
        .map_err(|_| {
            "Install Engine CLI from the companion package, then check again.".to_owned()
        })?;
    serde_json::from_slice::<Probe>(&output.stdout)
        .ok()
        .filter(|probe| {
            output.status.success() && probe.protocol > 0 && !probe.engine_version.is_empty()
        })
        .ok_or_else(|| "Install a compatible Engine CLI, then check again.".into())
}

/// An Engine CLI child controlled through its private pipes. Dropping it ends the child.
pub(crate) struct Control {
    child: Child,
    output: BufReader<ChildStdout>,
}

impl Control {
    pub(crate) fn spawn(configure: impl FnOnce(&mut Command)) -> Result<Self, String> {
        let mut command = Command::new(executable());
        configure(&mut command);
        let child = command
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .map_err(|e| e.to_string())?;
        Self::attach(child)
    }

    /// Takes over a started process whose stdin and stdout are piped.
    pub(crate) fn attach(mut child: Child) -> Result<Self, String> {
        let output = BufReader::new(child.stdout.take().ok_or("Missing service output")?);
        Ok(Self { child, output })
    }

    pub(crate) fn line(&mut self) -> Result<String, String> {
        let mut line = String::new();
        self.output
            .read_line(&mut line)
            .map_err(|e| e.to_string())?;
        Ok(line)
    }

    pub(crate) fn request(&mut self, request: &serde_json::Value) -> Result<String, String> {
        writeln!(
            self.child.stdin.as_mut().ok_or("Missing control channel")?,
            "{request}"
        )
        .map_err(|e| e.to_string())?;
        self.line()
    }
}

impl Drop for Control {
    fn drop(&mut self) {
        drop(self.child.stdin.take());
        // EOF closes the server and its sessions.
        let _ = self.child.wait();
    }
}

pub struct Service {
    control: Control,
    origin: String,
    library_key: String,
    port: u16,
}

/// A browser that currently holds access to the library.
#[derive(Clone, Debug, PartialEq, Deserialize)]
pub struct Browser {
    pub id: String,
    #[serde(default, rename = "browser")]
    name: String,
    pub allow_edits: bool,
    #[serde(default)]
    pub allow_fetch: bool,
    expires_at: DateTime<Utc>,
}

impl Browser {
    pub fn name(&self) -> &str {
        if self.name.is_empty() {
            "Browser"
        } else {
            &self.name
        }
    }

    pub fn time_left(&self, now: DateTime<Utc>) -> String {
        let minutes = ((self.expires_at - now).num_seconds().max(0) as u64)
            .div_ceil(60)
            .max(1);
        let (count, unit) = if minutes > 90 {
            (minutes.div_ceil(60), "hour")
        } else {
            (minutes, "minute")
        };
        let plural = if count == 1 { "" } else { "s" };
        format!("{count} {unit}{plural} left")
    }
}

/// A one-use code and the hosted page that accepts it.
pub struct Invitation {
    pub code: String,
    pub browser_url: String,
}

const STOPPED: &str = "The connection stopped. Pair a browser to start it again.";

#[derive(Serialize, Deserialize)]
pub struct Restart {
    pub port: u16,
    pub grants: serde_json::Value,
}

impl Service {
    pub(crate) fn attach(control: Control, origin: &str) -> Self {
        Self {
            control,
            origin: origin.to_owned(),
            library_key: String::new(),
            port: 0,
        }
    }

    fn request(&mut self, request: serde_json::Value) -> Result<String, String> {
        match self.control.request(&request) {
            Ok(line) if !line.is_empty() => Ok(line),
            _ => Err(STOPPED.into()),
        }
    }

    pub fn invite(&mut self, allow_edits: bool) -> Result<Invitation, String> {
        let line = self.request(serde_json::json!({
            "action": "approve", "library_key": self.library_key, "allow_edits": allow_edits,
            // The edit choice names mix fetching, so it approves both.
            "allow_fetch": allow_edits
        }))?;
        let approval: Approval = serde_json::from_str(&line)
            .map_err(|_| "Could not create a pairing code. Disconnect browsers you no longer use, then try again.")?;
        let fragment = url::form_urlencoded::Serializer::new(String::new())
            .append_pair("code", &approval.code)
            .finish();
        Ok(Invitation {
            browser_url: format!("{}/local?desktop={}#{fragment}", self.origin, self.port),
            code: approval.code,
        })
    }

    pub fn browsers(&mut self) -> Result<Vec<Browser>, String> {
        #[derive(Deserialize)]
        struct Sessions {
            sessions: Vec<Browser>,
        }
        let line = self.request(serde_json::json!({"action":"sessions"}))?;
        serde_json::from_str::<Sessions>(&line)
            .map(|active| active.sessions)
            .map_err(|_| "Could not read the approved browsers.".into())
    }

    /// Ends one browser's access and returns the browsers that remain.
    pub fn revoke(&mut self, id: &str) -> Result<Vec<Browser>, String> {
        self.request(serde_json::json!({"action":"revoke","session_id":id}))?;
        self.browsers()
    }

    pub fn stop_for_update(&mut self) -> Result<Restart, String> {
        let line = self.request(serde_json::json!({"action":"stop_for_update"}))?;
        let result: serde_json::Value =
            serde_json::from_str(&line).map_err(|_| "Could not preserve browser approval.")?;
        if !result["Origin"].is_string() {
            return Err("Could not preserve browser approval.".into());
        }
        Ok(Restart {
            port: self.port,
            grants: result,
        })
    }
}
#[derive(Deserialize)]
struct Ready {
    event: String,
    url: String,
    libraries: Vec<Library>,
}
#[derive(Deserialize)]
struct Library {
    key: String,
}
#[derive(Deserialize)]
struct Approval {
    code: String,
}

/// The FFmpeg that the macOS app carries beside Engine CLI. Apps opened from Finder
/// get a minimal PATH, so Engine CLI receives this program's full path. The Linux
/// package carries none and uses the one on PATH.
fn bundled_decoder(engine: &Path) -> Option<PathBuf> {
    let path = engine.with_file_name(format!("ffmpeg{}", std::env::consts::EXE_SUFFIX));
    (cfg!(target_os = "macos") && path.is_absolute() && path.is_file()).then_some(path)
}

/// Names the bundled FFmpeg for a process that decodes playback.
pub(crate) fn decoder_args() -> Vec<OsString> {
    bundled_decoder(&executable())
        .map(|path| vec!["--ffmpeg".into(), path.into_os_string()])
        .unwrap_or_default()
}

/// Explains a folder that cannot be opened as an Engine library.
pub fn library_problem(library: &Path) -> Option<&'static str> {
    if !library.is_dir() {
        Some(
            "This library folder is unavailable. Connect its drive or choose another folder, then try again.",
        )
    } else if !library.join("Database2/m.db").is_file() {
        Some(
            "This folder is not an Engine library. Choose the folder that contains Database2, usually named Engine Library.",
        )
    } else {
        None
    }
}

pub fn start(
    origin: &str,
    library: &Path,
    allow_edits: bool,
    restart: Option<&Restart>,
) -> Result<(Service, Option<Invitation>), String> {
    if let Some(problem) = library_problem(library) {
        return Err(problem.into());
    }
    check()?;
    let mut control = Control::spawn(|command| {
        command
            .args([
                "api",
                "companion",
                "--require-protocol",
                &PROTOCOL.to_string(),
                "--desktop-version",
                env!("CARGO_PKG_VERSION"),
                "--origin",
                origin,
                "--library",
            ])
            .arg(library)
            .args(decoder_args())
            .args(["--port", &restart.map_or(0, |s| s.port).to_string()]);
    })?;
    let line = control.line()?;
    let mut service = Service::attach(control, origin);
    let ready: Ready = serde_json::from_str(&line)
        .map_err(|_| "Could not open this library. Check the web app address and the library folder, then try again.")?;
    let library = ready
        .libraries
        .first()
        .filter(|_| ready.event == "ready")
        .ok_or("Library unavailable")?;
    service.library_key = library.key.clone();
    service.port = ready
        .url
        .strip_prefix("http://127.0.0.1:")
        .and_then(|value| value.parse::<u16>().ok())
        .ok_or("Invalid companion port")?;
    if let Some(saved) = restart {
        let line = service
            .request(serde_json::json!({"action":"resume_after_update","restart":saved.grants}))?;
        let result: serde_json::Value =
            serde_json::from_str(&line).map_err(|_| "Invalid recovery response.")?;
        if result["resumed"] != true {
            return Err("Could not restore approved browsers.".into());
        }
        return Ok((service, None));
    }
    let invitation = service.invite(allow_edits)?;
    Ok((service, Some(invitation)))
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;

    fn service(script: &str) -> Service {
        let child = Command::new("/bin/sh")
            .args(["-c", script])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .unwrap();
        let mut service =
            Service::attach(Control::attach(child).unwrap(), "https://music.example.com");
        service.library_key = "ab12".into();
        service.port = 4711;
        service
    }

    #[test]
    fn invitation_requests_the_chosen_access_and_links_to_the_hosted_page() {
        for (allow_edits, code) in [(false, "READ 0001"), (true, "EDIT 0002")] {
            let mut service = service(
                r#"read -r request
                case "$request" in
                    *'"library_key":"ab12"'*) ;;
                    *) echo '{"error":"approval_unavailable"}'; exit ;;
                esac
                case "$request" in
                    *'"allow_edits":true,"allow_fetch":true'*) echo '{"code":"EDIT 0002"}' ;;
                    *'"allow_edits":false,"allow_fetch":false'*) echo '{"code":"READ 0001"}' ;;
                esac"#,
            );
            let invitation = service.invite(allow_edits).unwrap();
            assert_eq!(invitation.code, code);
            assert_eq!(
                invitation.browser_url,
                format!(
                    "https://music.example.com/local?desktop=4711#code={}",
                    code.replace(' ', "+")
                )
            );
        }
    }

    #[test]
    fn revoking_one_browser_returns_those_that_remain() {
        let mut service = service(
            r#"read -r request
            echo '{"sessions":[
                {"id":"one","browser":"Safari","library_key":"ab12","allow_edits":true,"expires_at":"2026-01-01T12:00:00.123456789Z"},
                {"id":"two","library_key":"ab12","allow_edits":false,"expires_at":"2026-01-01T12:30:00Z"}]}' | tr -d '\n'
            echo
            read -r request
            case "$request" in *'"session_id":"one"'*) echo '{"revoked":true}' ;; *) exit ;; esac
            read -r request
            echo '{"sessions":[{"id":"two","library_key":"ab12","allow_edits":false,"expires_at":"2026-01-01T12:30:00Z"}]}'"#,
        );
        let browsers = service.browsers().unwrap();
        assert_eq!(browsers.len(), 2);
        assert_eq!(
            (browsers[0].name(), browsers[0].allow_edits),
            ("Safari", true)
        );
        assert_eq!(
            (browsers[1].name(), browsers[1].allow_edits),
            ("Browser", false)
        );
        assert_eq!(service.revoke("one").unwrap(), browsers[1..]);
        assert_eq!(service.browsers().unwrap_err(), STOPPED);
    }

    #[test]
    fn refused_invitation_does_not_look_like_a_code() {
        let mut service = service(r#"read -r request; echo '{"error":"approval_unavailable"}'"#);
        assert!(service.invite(false).is_err());
    }

    #[test]
    fn time_left_rounds_up_and_never_reads_as_zero() {
        let expires_at: DateTime<Utc> = "2026-01-01T12:00:00Z".parse().unwrap();
        let browser = Browser {
            id: "one".into(),
            name: "Safari".into(),
            allow_edits: false,
            allow_fetch: false,
            expires_at,
        };
        for (seconds, want) in [
            (12 * 3600, "12 hours left"),
            (12 * 3600 - 5, "12 hours left"),
            (90 * 60, "90 minutes left"),
            (61, "2 minutes left"),
            (60, "1 minute left"),
            (-5, "1 minute left"),
        ] {
            let now = expires_at - chrono::Duration::seconds(seconds);
            assert_eq!(browser.time_left(now), want, "{seconds}");
        }
    }

    #[test]
    fn only_a_decoder_beside_the_engine_is_bundled() {
        let dir = tempfile::tempdir().unwrap();
        let engine = dir.path().join("engine-cli");
        assert_eq!(bundled_decoder(&engine), None);
        assert_eq!(bundled_decoder(Path::new("engine-cli")), None);
        let decoder = dir.path().join("ffmpeg");
        std::fs::write(&decoder, "").unwrap();
        assert_eq!(
            bundled_decoder(&engine),
            cfg!(target_os = "macos").then_some(decoder)
        );
    }

    #[test]
    fn library_folder_problems_name_the_recovery() {
        let dir = tempfile::tempdir().unwrap();
        let library = dir.path().join("Engine Library");
        assert!(
            library_problem(&library)
                .unwrap()
                .contains("Connect its drive")
        );
        std::fs::create_dir_all(library.join("Database2")).unwrap();
        assert!(library_problem(&library).unwrap().contains("Database2"));
        std::fs::write(library.join("Database2/m.db"), "").unwrap();
        assert_eq!(library_problem(&library), None);
    }
}
