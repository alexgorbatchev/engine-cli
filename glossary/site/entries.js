// Codes are permanent. Requests, links and media files all refer to them.
export const title = "Engine Companion Glossary";
export const intro =
  "Use a name or code to ask for changes, like “Make B02 shorter.” Each example lists what you can adjust.";
// `href` leads back to the application.
export const app = {
  name: "Engine Companion",
  href: "https://github.com/alexgorbatchev/engine-cli/tree/main/desktop",
};

// The part of the interface each example shows, in CSS pixels.
export const size = { width: 480, height: 288 };

// The first letter of each code selects its group.
export const groups = {
  W: "Window",
  C: "Connection",
  B: "Browsers",
  P: "Pairing",
  U: "Updates",
  R: "Remote access",
};

// Codes of removed entries. Never give one to something else.
export const retired = [];

const unreleased = "Not in the released app yet";

export const entries = [
  {
    code: "W01",
    name: "Settings window",
    description:
      "The app’s only window: a header above one panel for each subject. It can’t be resized by hand; its height follows its content.",
    adjustments: [
      ["Panel order", "Connection comes first and Updates last; Browsers could lead once the app is set up."],
      ["Height", "It grows and shrinks with its content; it could keep one height and scroll."],
    ],
    keywords: "main window screen page layout whole app",
  },
  {
    code: "W02",
    name: "App header",
    description: "The top row with the app’s icon, name and version on the left and the theme switch on the right.",
    adjustments: [
      ["Version", "Always shown beside the name; it could move to the Updates panel."],
      ["Icon size", "About as tall as two lines of text; a smaller one would shorten the row."],
    ],
    keywords: "title bar top bar logo version number branding",
  },
  {
    code: "W03",
    name: "Theme switch",
    description: "The Light and Dark choice in the app header. Selecting one changes the whole window at once.",
    adjustments: [
      ["Choices", "Light and Dark only; a third could follow the system."],
      ["Form", "Two labeled options; it could be one icon that switches."],
    ],
    keywords: "appearance mode toggle radio buttons color scheme",
  },
  {
    code: "W04",
    name: "Dark theme",
    description: "The window after choosing Dark. The layout stays the same; only the colors change.",
    adjustments: [
      ["Panel contrast", "Panels are slightly lighter than the window behind them; the gap could be wider."],
    ],
    keywords: "night mode appearance black colors",
  },
  {
    code: "W05",
    name: "Panel",
    description: "The rounded, bordered box that holds one subject, headed by a small icon and a title.",
    adjustments: [
      ["Density", "Generous space around the content and between panels; tighter spacing would shorten the window."],
      ["Outline", "A thin border marks each panel; spacing alone could separate them."],
    ],
    keywords: "section card group box container heading",
  },
  {
    code: "W06",
    name: "Focus ring",
    description: "The blue outline of the control that the keyboard will act on. It appears when moving with Tab.",
    adjustments: [
      ["Visibility", "Shown only while moving with the keyboard; it could also follow a click."],
      ["Thickness", "A thin line around the control; a thicker one is easier to spot."],
    ],
    keywords: "keyboard focus outline highlight tab selected accessibility",
  },
  {
    code: "C01",
    name: "Web app address",
    description:
      "The text field for the address of the hosted web app. It becomes plain text while the library is connected.",
    adjustments: [
      ["Placeholder", "An example address while the field is empty; it could be the real address of the hosted app."],
      ["Problem mark", "A wrong address is only reported below the buttons; the field itself could be marked."],
    ],
    keywords: "url input text field origin server host",
  },
  {
    code: "C02",
    name: "Library folder path",
    description:
      "The location of the chosen Engine library, in muted text. A path too long for the window loses its beginning, and hovering shows all of it.",
    adjustments: [
      ["Shortening", "A long path loses its beginning; it could lose its middle, or wrap."],
      ["Content", "The full path; it could be only the folder’s name and drive."],
    ],
    keywords: "directory location file path engine library truncated ellipsis",
  },
  {
    code: "C03",
    name: "Connection buttons",
    description: "The row that chooses the library folder, saves the settings and tests the connection.",
    adjustments: [
      ["Order", "Choosing the folder comes first and testing last; saving could come last."],
      ["Save button", "Saving is a separate step; changes could save themselves."],
    ],
    keywords: "choose folder save settings test connection actions toolbar",
  },
  {
    code: "C04",
    name: "First-run settings",
    description:
      "The Connection panel before anything is set: an empty address, “No folder selected”, and Choose folder… as the filled button.",
    adjustments: [
      ["Guidance", "Only the filled button hints at the first step; numbered steps could lead through setup."],
    ],
    keywords: "empty state onboarding setup new user blank start",
  },
  {
    code: "C05",
    name: "Connection message",
    description: "The muted line below the connection buttons that reports the result of the last action.",
    adjustments: [
      ["Position", "Below the buttons; it could sit beside the button that caused it."],
      ["Duration", "It stays until the next message; it could fade by itself."],
    ],
    keywords: "status feedback saved notice error result note",
  },
  {
    code: "C06",
    name: "Library problem",
    description:
      "The connection message when the chosen folder is missing or isn’t an Engine library. It follows the confirmation that the settings were saved.",
    adjustments: [
      ["Emphasis", "The same muted text as a success; it could use the warning color or an icon."],
      ["Position", "Below the buttons; it could sit beside the folder path."],
    ],
    keywords: "error warning unavailable drive disconnected missing folder invalid",
  },
  {
    code: "C07",
    name: "Connected notice",
    description:
      "Replaces the connection buttons while the library is served. It explains why the settings are locked and holds Disconnect.",
    adjustments: [
      ["Disconnect", "One click ends access for every browser; it could ask first."],
      ["Length", "Three sentences; most of it could appear only when Disconnect is selected."],
    ],
    keywords: "online running locked settings disconnect stop ready",
  },
  {
    code: "C08",
    name: "Connection test",
    description:
      "The Connection panel during a test, with Show pairing code and End test in place of the usual buttons.",
    adjustments: [
      ["Progress", "Nothing says that the test waits for a browser; a line or spinner could."],
    ],
    keywords: "testing trial end test check",
  },
  {
    code: "B01",
    name: "Browsers panel",
    description: "Lists the browsers that have access to the library, one row each, and lets you pair another.",
    adjustments: [
      ["Order", "The order in which the app reports them; it could put the longest access first."],
      ["Dividers", "Only space separates the browsers; lines could."],
    ],
    keywords: "approved devices clients sessions connected table",
  },
  {
    code: "B02",
    name: "Browser row",
    description:
      "One approved browser: its name, what it can do, the time its access has left, and Remove access.",
    adjustments: [
      ["Details", "Access and time left share the second line; the time could stand on its own."],
      ["Remove access", "A full button in every row; it could be a small icon."],
    ],
    keywords: "device entry item expiry time left revoke permission",
  },
  {
    code: "B03",
    name: "Access choice",
    description:
      "Decides whether the next browser can only browse and play, or can also rate tracks. A divider separates it from the browser list.",
    adjustments: [
      ["Default", "Browse and play only; it could remember the last choice."],
      ["Placement", "Always in the panel; it could move into the pairing dialog."],
    ],
    keywords: "permission radio read only edit ratings scope",
  },
  {
    code: "B04",
    name: "Pair button",
    description:
      "The filled button that asks for a pairing code. It reads Pair another browser once one has access.",
    adjustments: [
      ["Emphasis", "Always the filled button; it could turn plain once a browser is paired."],
      ["Width", "As wide as its label; it could span the panel."],
    ],
    keywords: "pair a browser add primary main action connect shield",
  },
  {
    code: "B05",
    name: "Unavailable pair button",
    description:
      "The pair button before the address and folder are set, or while an update is checked or required. It is faded and can’t be selected.",
    adjustments: [
      ["Explanation", "It only fades; a line could say what is still missing."],
      ["Visibility", "It stays in place; it could be hidden until it works."],
    ],
    keywords: "disabled greyed out inactive grayed",
  },
  {
    code: "B06",
    name: "Browser message",
    description: "The muted line at the top of the Browsers panel that confirms who gained or lost access. With nobody paired it reads No browser has access.",
    adjustments: [
      ["Duration", "It stays until the next change; it could fade after a few seconds."],
      ["Position", "Above the browser list; it could sit on the row it is about."],
    ],
    keywords: "status approved removed revoked no longer has access confirmation notice",
  },
  {
    code: "P01",
    name: "Pairing dialog",
    description:
      "Opens over the dimmed window with a one-use code and the steps for pairing. A connection test uses the same dialog with the title Test the connection.",
    adjustments: [
      ["Instructions", "A paragraph above the code and another below; they could be numbered steps."],
      ["Width", "It leaves a margin of the window on each side; it could be narrower."],
    ],
    keywords: "popup modal overlay pair a browser test the connection",
  },
  {
    code: "P02",
    name: "Pairing code",
    description: "The large six-digit code in its own box in the pairing dialog, with Copy code beside it.",
    adjustments: [
      ["Size", "Somewhat larger than the text around it; it could fill its box."],
      ["Alignment", "At the left with the copy button opposite; it could be centered."],
    ],
    keywords: "pin number digits one-time otp",
  },
  {
    code: "P03",
    name: "Copied confirmation",
    description: "A copy button after it is used: its label becomes Copied and its icon a tick.",
    adjustments: [
      ["Duration", "It stays until the dialog is opened again; it could return after a moment."],
    ],
    keywords: "clipboard copy code link success tick check",
  },
  {
    code: "P04",
    name: "Pairing actions",
    description: "The buttons at the bottom of the pairing dialog: Close, Copy link and Open web app.",
    adjustments: [
      ["Emphasis", "Open web app is filled; Copy link could be, for people who don’t use Chrome by default."],
      ["Close", "A button like the others; a cross in the corner could replace it."],
    ],
    keywords: "footer dialog buttons close copy link open web app",
  },
  {
    code: "P05",
    name: "Show pairing code",
    description:
      "Reopens the pairing dialog. It takes the place of the pair button when the dialog is closed while its code still works.",
    adjustments: [
      ["Emphasis", "A plain button; it could be filled like the pair button it replaces."],
      ["Time left", "Not shown; it could count down until the code expires."],
    ],
    keywords: "reopen code button pending waiting",
  },
  {
    code: "P06",
    name: "Dimmed background",
    description: "The shade over the window while a dialog is open. Nothing behind it can be used.",
    adjustments: [
      ["Darkness", "The window stays readable behind it; a darker shade would focus more on the dialog."],
      ["Dismissing", "Clicking the shade closes the pairing dialog; it could require Close."],
    ],
    keywords: "scrim backdrop overlay shade veil modal",
  },
  {
    code: "U01",
    name: "Updates panel",
    description: "The last panel in the window. It holds the weekly update checkbox and Check for updates.",
    adjustments: [
      ["Last check", "It doesn’t say when it last checked; a date could stand beside the button."],
      ["Position", "Last in the window; it could move behind a menu."],
    ],
    keywords: "software upgrade version section",
  },
  {
    code: "U02",
    name: "Weekly update checkbox",
    description: "Turns automatic weekly checking and installing on or off.",
    adjustments: [
      ["Default", "On for a new installation; it could be off until chosen."],
      ["Interval", "Weekly only; it could offer daily or monthly."],
    ],
    keywords: "automatic auto update tick box schedule",
  },
  {
    code: "U03",
    name: "Update progress",
    description:
      "Reads Checking… or Updating… beside the faded Check for updates button while the app is working.",
    adjustments: [
      ["Indicator", "Text only; a spinner or bar could show that it is moving."],
      ["Placement", "Beside the button; it could replace the button’s label."],
    ],
    keywords: "loading busy checking updating downloading spinner",
  },
  {
    code: "U04",
    name: "Update result",
    description: "The muted line at the bottom of the Updates panel that says how the last check ended.",
    adjustments: [
      ["Duration", "It stays until the next check; it could fade by itself."],
      ["Position", "Below the button; it could sit beside it."],
    ],
    keywords: "up to date latest version message note",
  },
  {
    code: "U05",
    name: "Required update",
    description:
      "A red line shown when this version is too old to connect. Pairing stays unavailable until the app is updated.",
    adjustments: [
      ["Placement", "Only in the Updates panel; it could also sit above the pair button it disables."],
      ["Emphasis", "A line of red text; it could be a banner across the window."],
    ],
    keywords: "warning error outdated old version blocked red mandatory",
  },
  {
    code: "U06",
    name: "Package download link",
    description:
      "A link beside Check for updates to the page with the full download. It appears when the app can’t update itself.",
    adjustments: [
      ["Visibility", "Only after the app can’t update itself; it could always be there."],
      ["Form", "A link with an arrow; it could be a button."],
    ],
    keywords: "download companion package failed fallback manual install external",
  },
  {
    code: "R01",
    name: "Remote access panel",
    description: "Offers the library to your other devices through an account. This is how it looks while turned off.",
    adjustments: [
      ["Explanation", "Two short sentences; it could list what other devices can do."],
      ["Position", "Between Browsers and Updates; it could join the Browsers panel."],
    ],
    note: unreleased,
    keywords: "sharing other devices phone away from home off turn on",
  },
  {
    code: "R02",
    name: "Account code dialog",
    description: "Shows the code to enter after signing in on the web. It stays open until the code is used or canceled.",
    adjustments: [
      ["Waiting line", "It says how long the code lasts; it could count down."],
      ["Code size", "Somewhat larger than the text around it; it could fill its box."],
    ],
    note: unreleased,
    keywords: "enroll add laptop sign in modal popup",
  },
  {
    code: "R03",
    name: "Account approval dialog",
    description:
      "Shows who signed in and asks what their devices may do. Nothing is shared before Approve is selected.",
    adjustments: [
      ["Account details", "Name, email and sign-in service; a picture could make the account easier to recognize."],
      ["Warning", "One muted sentence; it could stand out more."],
    ],
    note: unreleased,
    keywords: "share with this account confirm permission name email modal",
  },
  {
    code: "R04",
    name: "Shared library",
    description:
      "The Remote access panel while it is on: who the laptop is shared with, the library and its access, and the choice to allow ratings.",
    adjustments: [
      ["Summary", "A sentence with the laptop and account; it could be a table."],
      ["Turn off", "A plain button that asks first; it could be red here as well."],
    ],
    note: unreleased,
    keywords: "enabled on active sharing ratings checkbox",
  },
  {
    code: "R05",
    name: "Unreachable notice",
    description:
      "Added to the Remote access panel when the web app can’t be reached. It says that remote access will reconnect by itself.",
    adjustments: [
      ["Emphasis", "The same muted text as the rest; it could use the warning color or an icon."],
      ["Length", "Two sentences; the second could be left out."],
    ],
    note: unreleased,
    keywords: "offline connection lost error reconnecting",
  },
  {
    code: "R06",
    name: "Turn-off confirmation",
    description: "Asks before ending remote access, and says what will and won’t be affected. Its main button is red.",
    adjustments: [
      ["Safe choice", "Cancel and Turn off sit side by side; Cancel could be the filled one."],
      ["Detail", "It names what stays unaffected; that could be left out."],
    ],
    note: unreleased,
    keywords: "are you sure confirm danger remove disable modal",
  },
];
