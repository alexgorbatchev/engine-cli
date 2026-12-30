// How to photograph each entry of site/entries.js. `node refresh.mjs --help` lists the commands.
const main = "desktop/src/main.rs";
const remote = "desktop/src/remote.rs";

const screenshots = (...options) => ["just", "companion-screenshots", ...options, "--"];

// Boxes are in the logical pixels of the window, which is 580 wide.
const box = (x, y, width, height) => ({ x, y, width, height });

// The window's own colors, continued beside a picture that is wider than the window.
const light = "#fcfaf7";
const dark = "#252525";
const dimmed = "#b3b1ae";

export default {
  // The project. `source` paths start here.
  root: new URL("..", import.meta.url),

  // Remote access is left out of released packages, so only its own entries are built with it.
  scenes: {
    companion: screenshots(),
    remote: screenshots("--features", "remote-access"),
  },

  // Media files hold this many pixels for each pixel of `size` in site/entries.js.
  scale: 2,

  // Code that every picture depends on: colors, fonts and the made-up data.
  shared: [`${main}#fn initialize_ui`, `${main}#fn section(`, "desktop/examples/screenshots.rs#fn fixture("],

  // Whole windows with their parts marked, for the Screens tab.
  screens: {
    "First run": { scene: "companion/first-run" },
    "Ready to pair": { scene: "companion/settings" },
    "Web app address checked": { scene: "companion/address-responded" },
    "Browsers connected": { scene: "companion/approved" },
    "Pairing a browser": { scene: "companion/pairing" },
    "Update required": { scene: "companion/update-required" },
    "Remote access on": { scene: "remote/remote-on" },
  },

  captures: {
    W01: { source: `${main}#impl Render for Desktop {`, scene: "companion/settings", background: light },
    W02: { source: [`${main}#.child(img(APP_ICON.clone())`, `${main}#.child(format!("v{VERSION}"))`], scene: "companion/settings", target: box(20, 20, 540, 40), spotlight: true },
    W03: { source: [`${main}#[Choice::new("light", "Light")`, `${main}#fn set_appearance(`], scene: "companion/settings", target: box(422, 28, 138, 24), spotlight: true },
    W04: { source: `${main}#fn apply_appearance(`, scene: "companion/settings-dark", background: dark },
    W05: { source: `${main}#fn section(`, scene: "companion/settings", target: box(20, 76, 540, 224), spotlight: true },
    W06: { source: `${main}#FocusScope::new(&self.focus)`, scene: "companion/keyboard-focus", target: box(37, 255, 156, 28) },
    C01: { source: `${main}#let mut connection = section(`, scene: "companion/settings", target: box(37, 131, 507, 52), spotlight: true },
    C02: { source: `${main}#.id("library-path")`, scene: "companion/settings", target: box(37, 197, 200, 44), spotlight: true },
    C03: { source: [`${main}#Button::new("library", "Choose folder…")`, `${main}#Button::new("save", "Save settings")`, `${main}#Button::new("test", label)`], scene: "companion/settings", target: box(37, 255, 443, 28), spotlight: true },
    C04: { source: [`${main}#|| "No folder selected".into()`, `${main}#Button::new("library", "Choose folder…")`], scene: "companion/first-run", target: box(20, 76, 540, 224), spotlight: true },
    C05: { source: [`${main}#fn status(`, `${main}#fn saved_note(`], scene: "companion/saved", target: box(37, 295, 220, 22), spotlight: true },
    C06: { source: [`${main}#fn saved_note(`, "desktop/src/service.rs#pub fn library_problem("], scene: "companion/folder-problem", target: box(37, 295, 476, 66), spotlight: true },
    C07: { source: [`${main}#Your library is ready for approved browsers.`, `${main}#Button::new("disconnect", "Disconnect")`], scene: "companion/approved", target: box(37, 253, 507, 62), spotlight: true },
    C09: { source: [`${main}#fn check_web_app(`, `${main}#&& origin.as_deref() == Some(check.origin.as_str())`], scene: "companion/address-responded", target: box(37, 295, 278, 22), spotlight: true },
    B01: { source: `${main}#fn browsers_section(`, scene: "companion/approved", target: box(20, 350, 540, 358), background: light },
    B02: { source: `${main}#for (index, browser) in self.browsers.iter()`, scene: "companion/approved", target: box(37, 497, 507, 40), spotlight: true },
    B03: { source: [`${main}#if choosing {`, `${main}#fn access_label(`], scene: "companion/approved", target: box(37, 574, 246, 76), spotlight: true },
    B04: { source: `${main}#.when(choosing, |actions| {`, scene: "companion/approved", target: box(37, 663, 202, 28), spotlight: true },
    B05: { source: [`${main}#.when(choosing, |actions| {`, `${main}#let ready = self.library.is_some()`], scene: "companion/first-run", target: box(37, 460, 156, 28), spotlight: true },
    B06: { source: [`${main}#fn show_browsers(`, `${main}#if connected && !self.connection.is_empty() {`], scene: "companion/approved", target: box(37, 402, 196, 22), spotlight: true },
    P01: { source: `${main}#fn pairing_dialog(`, scene: "companion/pairing", target: box(71, 143, 438, 359), background: dimmed },
    P02: { source: `${main}#fn pairing_dialog(`, scene: "companion/pairing", target: box(95, 276, 389, 56), spotlight: true },
    P03: { source: `${main}#let copy_button = |id`, scene: "companion/pairing-copied", target: box(380, 290, 93, 28), spotlight: true },
    P04: { source: `${main}#fn pairing_dialog(`, scene: "companion/pairing", target: box(147, 450, 338, 28), spotlight: true },
    P05: { source: `${main}#fn show_code_button(`, scene: "companion/pairing-closed", target: box(37, 436, 159, 28), spotlight: true },
    P06: { source: `${main}#fn pairing_dialog(`, scene: "companion/pairing", background: light },
    U01: { source: `${main}#let updates = section(`, scene: "companion/settings", target: box(20, 521, 540, 130), spotlight: true },
    U02: { source: `${main}#Checkbox::new("weekly"`, scene: "companion/settings", target: box(37, 574, 260, 18), spotlight: true },
    U03: { source: `${main}#let update_actions = div()`, scene: "companion/checking", target: box(223, 608, 80, 22), spotlight: true },
    U04: { source: [`${main}#let updates_note = if`, `${main}#fn check_updates(`], scene: "companion/up-to-date", target: box(37, 646, 154, 22), spotlight: true },
    U05: { source: [`${main}#let updates_note = if`, `${main}#fn required(`], scene: "companion/update-required", target: box(37, 646, 278, 22), spotlight: true },
    U06: { source: `${main}#fn release_link(`, scene: "companion/update-failed", target: box(223, 608, 226, 24), spotlight: true },
    R01: { source: `${remote}#fn remote_section(`, scene: "remote/remote-off", target: box(20, 521, 540, 153), spotlight: true },
    R02: { source: `${remote}#fn remote_dialog(`, scene: "remote/remote-code", target: box(71, 266, 438, 308) },
    R03: { source: `${remote}#View::Approve(account) => {`, scene: "remote/remote-approve", target: box(71, 188, 438, 464), background: dimmed },
    R04: { source: `${remote}#fn remote_section(`, scene: "remote/remote-on", target: box(20, 521, 540, 198), spotlight: true },
    R05: { source: `${remote}#if !reachable {`, scene: "remote/remote-offline", target: box(37, 643, 500, 64), spotlight: true },
    R06: { source: `${remote}#if self.remote.confirming_removal {`, scene: "remote/remote-turn-off", target: box(71, 349, 438, 187) },
  },
};
