use serde::{Deserialize, Serialize};
use std::{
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

pub struct Service {
    child: Child,
    output: BufReader<ChildStdout>,
    port: u16,
}

#[derive(Serialize, Deserialize)]
pub struct Restart {
    pub port: u16,
    pub grants: serde_json::Value,
}

impl Service {
    fn control(&mut self, request: serde_json::Value) -> Result<String, String> {
        writeln!(
            self.child.stdin.as_mut().ok_or("Missing control channel")?,
            "{request}"
        )
        .map_err(|e| e.to_string())?;
        let mut line = String::new();
        self.output
            .read_line(&mut line)
            .map_err(|e| e.to_string())?;
        Ok(line)
    }
    pub fn stop_for_update(&mut self) -> Result<Restart, String> {
        let line = self.control(serde_json::json!({"action":"stop_for_update"}))?;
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
impl Drop for Service {
    fn drop(&mut self) {
        drop(self.child.stdin.take());
        // EOF closes the server and its sessions.
        let _ = self.child.wait();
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

pub fn start(
    origin: &str,
    library: &Path,
    restart: Option<&Restart>,
) -> Result<(Service, String, u16), String> {
    check()?;
    let mut child = Command::new(executable())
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
        .args(["--port", &restart.map_or(0, |s| s.port).to_string()])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .map_err(|e| e.to_string())?;
    let output = BufReader::new(child.stdout.take().ok_or("Missing service output")?);
    let mut service = Service {
        child,
        output,
        port: 0,
    };
    let mut line = String::new();
    service
        .output
        .read_line(&mut line)
        .map_err(|e| e.to_string())?;
    let ready: Ready = serde_json::from_str(&line)
        .map_err(|_| "Could not open this library with the selected hosted origin.")?;
    let library = ready
        .libraries
        .first()
        .filter(|_| ready.event == "ready")
        .ok_or("Library unavailable")?;
    let approval =
        serde_json::json!({"action":"approve","library_key":library.key,"allow_edits":false});
    let port = ready
        .url
        .strip_prefix("http://127.0.0.1:")
        .and_then(|value| value.parse::<u16>().ok())
        .ok_or("Invalid companion port")?;
    service.port = port;
    if let Some(saved) = restart {
        let line = service
            .control(serde_json::json!({"action":"resume_after_update","restart":saved.grants}))?;
        let result: serde_json::Value =
            serde_json::from_str(&line).map_err(|_| "Invalid recovery response.")?;
        if result["resumed"] != true {
            return Err("Could not restore approved browsers.".into());
        }
        return Ok((service, "Browser connection restored.".into(), port));
    }
    let line = service.control(approval)?;
    let approval: Approval =
        serde_json::from_str(&line).map_err(|_| "Could not issue a pairing code.")?;
    Ok((
        service,
        format!("{}   Pairing code {}", ready.url, approval.code),
        port,
    ))
}
