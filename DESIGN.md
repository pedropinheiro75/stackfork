---
name: Berth
description: The design system of the stackfork dashboard. A dense git and Docker console, dark first, that draws every branch as a fork of its repository.
colors:
  # dark theme values; static/tokens.css is the source of both themes
  canvas: "#0F1116"
  chrome: "#14161D"
  raised: "#1A1D26"
  overlay: "#232733"
  selected: "#262B38"
  tile: "#232733"
  line: "#252935"
  line-strong: "#363C4D"
  line-control: "#626A82"
  fg: "#F1F0EC"
  fg-muted: "#A8ADBC"
  fg-subtle: "#8E94A6"
  accent: "#614DFF"
  accent-strong: "#6D5AFF"
  accent-text: "#AEA2FF"
  on-accent: "#FFFFFF"
  focus: "#AEA2FF"
  ok: "#3CC48A"
  attention: "#F0BF4A"
  failed: "#FF7D74"
  busy: "#5CC6EA"
  off: "#8E94A6"
  branch-main: "#6B7386"
  branch-1: "#4C8DF6"
  branch-2: "#E0569B"
  branch-3: "#D9772B"
  branch-4: "#8F7BF0"
typography:
  title:
    fontFamily: "Geist, system-ui, sans-serif"
    fontSize: "20px"
    fontWeight: 600
    lineHeight: "26px"
    letterSpacing: "-0.012em"
  heading:
    fontFamily: "Geist, system-ui, sans-serif"
    fontSize: "15px"
    fontWeight: 600
    lineHeight: "20px"
  body:
    fontFamily: "Geist, system-ui, sans-serif"
    fontSize: "13px"
    fontWeight: 400
    lineHeight: "18px"
  body-strong:
    fontFamily: "Geist, system-ui, sans-serif"
    fontSize: "13px"
    fontWeight: 500
    lineHeight: "18px"
  small:
    fontFamily: "Geist, system-ui, sans-serif"
    fontSize: "12px"
    fontWeight: 400
    lineHeight: "16px"
  micro:
    fontFamily: "Geist, system-ui, sans-serif"
    fontSize: "11px"
    fontWeight: 600
    lineHeight: "14px"
    letterSpacing: "0.04em"
  mono:
    fontFamily: "'Geist Mono', ui-monospace, monospace"
    fontSize: "12px"
    fontWeight: 400
    lineHeight: "18px"
  branch:
    fontFamily: "'Geist Mono', ui-monospace, monospace"
    fontSize: "13px"
    fontWeight: 500
    lineHeight: "18px"
rounded:
  xs: "4px"
  sm: "6px"
  md: "8px"
  lg: "12px"
  full: "9999px"
spacing:
  "1": "4px"
  "2": "8px"
  "3": "12px"
  "4": "16px"
  "5": "20px"
  "6": "24px"
  "8": "32px"
components:
  button-primary:
    backgroundColor: "{colors.accent}"
    textColor: "{colors.on-accent}"
    typography: "{typography.body-strong}"
    rounded: "{rounded.sm}"
    height: "30px"
    padding: "0 12px"
  button-secondary:
    backgroundColor: "{colors.raised}"
    textColor: "{colors.fg}"
    typography: "{typography.body-strong}"
    rounded: "{rounded.sm}"
    height: "30px"
    padding: "0 12px"
  button-ghost:
    backgroundColor: "transparent"
    textColor: "{colors.fg-muted}"
    typography: "{typography.body-strong}"
    rounded: "{rounded.sm}"
    height: "30px"
    padding: "0 12px"
  button-icon:
    backgroundColor: "{colors.raised}"
    textColor: "{colors.fg-muted}"
    rounded: "{rounded.sm}"
    size: "28px"
  filter-pill:
    backgroundColor: "transparent"
    textColor: "{colors.fg-muted}"
    typography: "{typography.small}"
    rounded: "{rounded.full}"
    height: "28px"
    padding: "0 10px"
  tag:
    backgroundColor: "{colors.tile}"
    textColor: "{colors.fg-muted}"
    rounded: "{rounded.xs}"
    height: "18px"
    padding: "0 6px"
  input:
    backgroundColor: "{colors.raised}"
    textColor: "{colors.fg}"
    typography: "{typography.body}"
    rounded: "{rounded.sm}"
    height: "30px"
    padding: "0 10px"
  menu:
    backgroundColor: "{colors.overlay}"
    rounded: "{rounded.md}"
    padding: "4px"
  modal:
    backgroundColor: "{colors.overlay}"
    rounded: "{rounded.lg}"
    padding: "24px"
---

# Berth

Berth is the design system of the stackfork dashboard: the place where the branches of a developer dock. One person scans it dozens of times a day, offline, from an embedded Go binary.

## Overview

**Mode: Operate.** Every screen is a task: find the branch, open its app, see what is broken, start another one, free disk. Alignment and readable states come before expression. The brand lives in three details: the fork that every branch draws, the mono voice, and one violet button per screen.

**Principles**

1. **The drawing is the product.** One stack, forked into many copies. A repository is a stack, `main` sits on its trunk, and every other branch forks from it in a colour of its own.
2. **A state is a shape and a word, never colour alone.** Colour is the third cue.
3. **Stopped is normal.** Most branches are stopped most of the time. Stopped is grey. Red means broken.
4. **One filled button per screen.** The violet fill (`accent`) marks what a newcomer does next. Row actions are icons, or one button with a word when that is the thing to do.
5. **Branch over path.** A person knows a branch by its name. The address comes second, and the path is in the menu.
6. **Columns, not sentences.** Lists are aligned cells under small headers. Explanations go in tooltips and notices.
7. **Calm by default.** A filled surface is for a condition that needs a person.
8. **A poll never moves a person.** The focus, the open menu, the scroll position and the open rows survive every update.

**Theme.** Dark and light both ship. The default follows the system (`prefers-color-scheme`). The button in the top bar goes from system to light to dark and stores the choice (`stackfork-theme` in `localStorage`).

**Fonts.** `Geist` for text and `Geist Mono` for data are embedded as variable woff2 files (SIL OFL 1.1, `/static/fonts/`) with `font-display: swap`. If one fails to load, the system fonts take over.

**Icons.** One sheet of SVG symbols in the page (`templates/icons.html.tmpl`): [Lucide](https://lucide.dev) at 15 px, plus the stack, the fork and the logo, which are our own. `icon` in `dot.go` and in `app.js` write a `<use>` of a symbol. The state shapes are symbols of the same sheet.

**Where it lives.** The page is `templates/index.html.tmpl`, the list `templates/environments.html.tmpl`, the tokens `static/tokens.css`. The server writes the list, for the first page and for every poll (`GET /fragments/environments`). `app.js` puts in place the parts that changed. No other code draws a row. When the dashboard has another version than the page, the page loads again.

## Colors

`static/tokens.css` holds every colour value, and no other file does. A test checks that `app.css` has none, that the two light blocks are equal, and that text passes 4.5:1 on every surface.

### Neutrals

| Token | Dark | Light | Usage |
|---|---|---|---|
| `canvas` | `#0F1116` | `#FAFAFC` | The page behind the content. |
| `chrome` | `#14161D` | `#F1F2F6` | Top bar, sidebar and status bar. |
| `raised` | `#1A1D26` | `#FFFFFF` | Buttons, inputs, the engine card, Activity. |
| `overlay` | `#232733` | `#FFFFFF` | Menus, popovers, dialogs, toasts. |
| `card` | `#14161D` | `#FFFFFF` | Cards of a page, and the track of a switch. |
| `selected` | `#262B38` | `#FFFFFF` | The current view in the sidebar. |
| `tile` | `#232733` | `#E7E9F0` | The tile of a repository, tags, value chips. |
| `well` | `#0B0C10` | `#F4F5F8` | Log text. |
| `line` | `#252935` | `#E3E5EC` | Hairline between rows. |
| `line-strong` | `#363C4D` | `#CDD1DC` | Border of a button, a menu and a notice, and the branch line of a stopped branch. |
| `line-control` | `#626A82` | `#8B91A3` | Border of an input, and of a button under the pointer. |
| `fg` | `#F1F0EC` | `#15171E` | Text. |
| `fg-muted` | `#A8ADBC` | `#535A6B` | Secondary text: addresses, states, hints. |
| `fg-subtle` | `#8E94A6` | `#5F6678` | Headers, counts, paths. The floor for text (4.67:1 in the worst case). |

### Accent

| Token | Dark | Light | Usage |
|---|---|---|---|
| `accent` | `#614DFF` | `#614DFF` | Fill of the one primary button and of a switch that is on. Text on it is `on-accent` (5.23:1). |
| `accent-strong` | `#6D5AFF` | `#4F3AEF` | The primary button under the pointer. |
| `accent-text` | `#AEA2FF` | `#4B36F0` | Links, ports, the icon of the current view. |
| `focus` | `#AEA2FF` | `#4B36F0` | The 2 px focus ring. |
| `accent-soft`, `accent-line` | alpha | alpha | Fill and border of a chosen filter and of a button whose menu is open. |

### State system

Five tones. Each has a text colour, a `-bg` tint and a `-line` for notices and chips, and a stronger `dot-*` for its shape.

| Tone | Dark | Light | Meaning | Shape |
|---|---|---|---|---|
| `ok` | `#3CC48A` | `#12734A` | running, healthy, Docker and the proxy answer | dot |
| `attention` | `#F0BF4A` | `#855800` | partial, not confirmed, unhealthy, restarting, uncommitted changes, disk from 85 % | half circle |
| `failed` | `#FF7D74` | `#B4232A` | a failed seed, start or wake, a missing checkout, Docker silent, a button that deletes | circle with a slash |
| `busy` | `#5CC6EA` | `#0A6680` | starting, changing state, waiting for a dependency | turning arc |
| `off` | `#8E94A6` | `#5F6678` | stopped (ring), sleeping (moon), optional, not started | ring or moon |

Unknown is a question mark in `fg-muted`: nobody knows, so it is not a warning.

In the light theme the dots of `attention` and `off` are below 3:1. The word next to them carries the state.

**The Red Budget Rule.** `failed` appears only next to a thing that is broken or on a button that deletes.

### Branch colours

Each branch of a repository has a colour, from `branch-1` to `branch-4`. The branch that the others fork from (`main`) is grey, `branch-main`. The server chooses (`inventory.setLanes`) and sends the number as `lane`, so every page of the dashboard shows the same one.

- The name of the branch picks the colour, so it tends to stay the same when other branches come and go.
- When two branches of a repository pick the same one, the branch that runs or sleeps chooses first, and the other takes the next free colour. After four branches the colours repeat.
- The colour never carries a state. It marks the fork and the node. In Environments a stopped branch is grey.

### Technology tints

A service has a 22 px tile with its logo in the colour of its technology (`tech-*`) on 15 % of it. A service that is off has its tile at 40 %. The logos are in `static/icons/`. A service that the project builds has the logo and the name of the image that its Dockerfile starts from, such as `node:22-alpine`. The name of its own image is one that only stackfork needs.

### Surfaces and shadows

Depth is mostly hairlines. `shadow-popover` is for menus, popovers and toasts, `shadow-modal` for dialogs. No glow, no gradient, no blur.

## Typography

| Style | Family | Size / line | Weight | Usage |
|---|---|---|---|---|
| `title` | Geist | 20 / 26 | 600 | The name of the view. |
| `heading` | Geist | 15 / 20 | 600 | A repository, a section, the head of Activity. |
| `body` | Geist | 13 / 18 | 400 | Default text. |
| `body-strong` | Geist | 13 / 18 | 500 | Buttons, services, the title of a notice. |
| `small` | Geist | 12 / 16 | 400 | Addresses, reasons, memory, hints, the status bar. |
| `micro` | Geist | 11 / 14, uppercase | 600 | Column headers and the groups of the sidebar, nothing else. |
| `branch` | Geist Mono | 13 / 18 | 500 | The name of a branch in Environments. |
| `mono` | Geist Mono | 12 / 18 | 400 | Ports, commands, images, SHAs, logs (12 / 17). |

Numbers are tabular. Text is never below 11 px, and a sentence never below 12 px. A branch name that does not fit ends in an ellipsis and has the whole name as its `title`.

**The Mono Means Data Rule.** What a person could paste into a terminal or a browser is mono. The address under a branch is the exception: it is long and secondary, and Geist is narrower.

## Layout

### Shell

```
+-----------------------------------------------------------------+
| [sidebar] [back] [forward]   [search or run] [activity] [theme] |  48 px
+--------------+--------------------------------------------------+
| stackfork    | Environments  (All 7)(Running 4)...  [find][+]   |  68 px, sticky
| WORKSPACE    | notices of the page                              |
|  Environments|                                                  |
|  Repositories| content                                          |
| THIS MACHINE |                                                  |
|  Processes   |                                                  |
| ENGINE       |                                                  |
|  Disk        |                                                  |
|  Settings    |                                                  |
| [engine card]|                                                  |
+--------------+--------------------------------------------------+
| last activity                      Docker . Proxy . version     |  26 px
+-----------------------------------------------------------------+
```

- **Sidebar** (232 px): the five views with their counts, in the groups Workspace, This machine and Engine. Arrow keys move, Enter selects. Up to 1240 px it shows icons only (64 px). The first button of the top bar changes the form, and the browser remembers it (`stackfork-side`).
- **Engine card**, at the foot of the sidebar: Docker, how many environments run, and the port of the proxy. It opens a popover with a switch for the proxy (off asks first when it matters to somebody), a switch for `resume_on_start`, `Try again` when Docker is silent, and links to Disk and Settings.
- **Search or run a command**: a field in the top bar (320 px, an icon on a phone) that opens the dialog of that name. So do `⌘ K` on a Mac and `Ctrl K` elsewhere.
- **Page head**: the name of the view and its tools. It stays in place while the content scrolls.
- **Notices of the page**: the dashboard does not answer (the page then fades its last state), Docker does not answer (red, no dismiss), the proxy is stopped, the Docker disk is from 85 % full (red from 95 %).
- **Status bar**: the last thing that happened, how Docker and the proxy are, the version. A click on the left side opens **Activity**.
- **Activity**: a panel over the lower part of the content with the results since the page opened, the last 500 at most. A command that prints more than a line opens it, with the output under the result. It lives in the page. The dashboard keeps no record of it.
- **Back and forward** walk through the views. Each view has a hash (`#environments`, `#environment/PROJECT`, `#processes`, `#repos`, `#disk`, `#settings`, `#project/NAME` with its tabs). `#instances` and `#cleanup` still work. When the focus was in the view that goes away, the name of the next one takes it.

| Width | What changes |
|---|---|
| Above 1240 px | The sidebar has names. |
| 720 to 1240 px | The sidebar has icons. The columns get narrower. |
| 720 to 940 px | The services go under the name, and the memory column goes away. |
| Below 720 px | The views go to the bottom with the engine on a strip above them. A row has two lines, one button and the menu, which then has the other actions too. |

Nothing scrolls sideways at 390 px, except the filters.

### Environments

```
      NAME                              STATE        SERVICES     MEMORY
[=]  acme-web   3 of 4 running   Live                    ~/code/acme-web  [+] [...]
 |   main                               o Running    [n][r][p] >  612 MB   [open][restart][stop][...]
 |   acme-web.localhost
 |-o feature/invoices   3 overrides     o Running    [n][r][p] v  648 MB   [open][restart][stop][...]
 |   |- app    node:22                  o Running    :27451 [copy]         [logs][restart][stop][...]
 |   `- db     postgres:17              o Running    :27452 [copy][link]   [logs][restart][stop][...]
 |-o fix/login                          o Running    [n][r][p] >  214 MB   [open][restart][stop][...]
 |                                      / Seed failed
 |   ( ! Database seed failed   npm: not found                [View log] [Retry seed] )
 :.o spike/search                       ( Sleeping   [n][r][p] >    0 MB   [Wake][...]
 '.. > 8 stopped   chore/deps, docs/readme and 6 more                                  Show
```

**Repository** (52 px): the stack tile, the name, which opens the page of the repository, how many of its branches run, `Live` when live mode is on, and the path. `+` and the menu ask which branch to start.

**Branch** (56 px): the name in `branch`, which opens the page of the branch, then the address as a link while its app runs.

- The trunk is a 2 px line from the tile. `main` sits on it. The other branches curve away from it to a 10 px node.
- A filled node is on. A hollow node on a dashed line sleeps. A grey ring on a grey line is off.
- Tags after the name: `3 overrides` goes to the variables, and `2 warnings` opens what it counts, `Pinned`, `Active work`, `Setup unverified`, `legacy`.
- The state has its reason under it, and a problem on a line of its own.
- Up to four services fit as tiles, then `+2`. Local apps share one tile with a laptop and their number. A click on the tiles opens the services.
- `Open App`, `Restart` and `Stop` are icons. `Start`, `Wake`, `Start manually`, `Restart web` and `Clean up` have their word, because the row waits for them.
- The menu has the rest: the actions without a button, the other addresses of the branch (one that cannot open yet is there, disabled), `Show logs`, `Variables`, `Last start`, auto sleep and pin, the copy items, `Reset environment`, `Reset from main`, and `Remove environment and data` last, in red. Those three ask first.

**Service** (44 px), on a thinner line under its branch: tile, name, image or process summary, `hot reload` or `rebuild on change`, state, ports, `Logs`, `Restart` and `Stop`, or `Start`. A click on the name shows ports, volumes, health check, dependencies, variables and source files. A port that Docker chooses later reads `port assigned on start`. `proxy :26607` is the address that the proxy gives a service, when the row of the branch has another one.

**Notices of a branch** go under its row: a failed seed, a failed or interrupted run, a merged pull request, one-off containers. A failed run can be dismissed, and the browser remembers it (`sf-dismissed-runs`). Warnings stay behind their tag, which opens the row.

**Order.** Repositories with something on come first, then the newest activity, then the name. The sort menu also offers `Last activity` and `Name`. In a repository: the trunk, what is on, what sleeps, what needs a look, and what is stopped.

**Fold.** When more than three stopped branches of a repository ask for nothing, they share one line that opens. A filter and a search look inside it.

**Filters.** One pill per state that a branch has, with its count, then `Problems`. `Find a branch` matches the repository, the branch, the path, the project and the address. The trunk ends at the last row that shows.

**Loading, empty, no match.** While the first inventory is read, static blocks stand in for the rows, the engine says `Checking Docker` and nothing is red. Without branches the page shows the way to the first one. A search without a match says so and offers `Show all`.

**The way to the first branch.** Three steps on the line of a repository, one for each branch of the mark:

```
[mark]
Run every branch at once
One stack, forked into as many isolated copies as you need.
 |
 |-(v)  Pick the folder that holds your code
 |      5 repositories in ~/code   Change
 |-o    Set up a project with your agent
 |      Claude Code, Codex or Copilot CLI reads it once and saves how it starts.
 |      [Set up acme-web]   Show all 5
 '.o    Start a branch
        Each one runs on its own ports, database and address. As many as your memory allows.
```

- The step that comes next is the current one, and it has the filled button. One that waits looks like a branch that sleeps. One that is done has a check, and says what came out of it.
- The field begins with a folder of this machine that has a usual name, such as `~/code` or `~/Projects`. stackfork looks in it only after `Add folder`. What is wrong with a folder shows under the field, and what a person typed stays there.
- A folder without a repository keeps the first step open. When somebody began with the set up of a repository, the second step is about that one, else about the one with the newest commit.
- The server decides the step from the folders and the last scan (`firstRunOf`), so a poll brings the next one, also when an agent ends its work. The focus goes to its button. While the first scan is on its way the step says so.
- When the last environment goes, the steps are back. The third one is next while a repository has a set up.

**Remembered in the browser:** the open rows (`stackfork:open:PROJECT`), the open folds (`stackfork:fold:PATH`), the order (`stackfork:sort`).

**States and actions.** The server decides (`inventory.Decide`) and sends the result as `view` with each instance. Environments, the page of a repository, the macOS menu and `stackfork list` show it and decide nothing. The first row that matches wins:

| When | State | Reason | Actions, first one first |
|---|---|---|---|
| The dashboard removes it now | `◔ Removing…` | | |
| The folder or the branch is gone | `⊘ Checkout missing`, `⊘ Branch missing` | its folder is gone | Clean up |
| A run is in progress | `◔ Starting…`, `◔ Resetting…` | step 3 of 6 | View run, Open App |
| Docker does not answer and nothing proves a stop | `? Unknown` | running at 14:30 | Open App of a local app |
| A sleep or a wake is in progress | `◔ Changing state` | going to sleep | Wake, Stop |
| The same, when its time is over | `◐ Not confirmed` | db still runs | Wake, Start manually, Stop |
| Something it needs is down or does not answer | `◐ Partial` | db is down | Start, or Restart web when Start would not fix it; Open App, Stop, Restart |
| Everything it needs runs | `● Running` | db is unhealthy | Open App, Stop, Restart |
| Auto sleep stopped it | `○ Sleeping` | URL wake unavailable | Wake, Start manually, Stop and disable wake |
| Nothing runs | `○ Stopped` | | Start |

- **Partial is narrow**: a service that the last start selected, a local app of the plan, or a local server that ended by itself or does not answer. A finished command, an app that a person stopped and a service that the mode leaves out do not count.
- **A problem never replaces the state**: `Seed failed`, `Start failed` and `Wake failed` sit beside it, and the first two also have a notice with the detail.
- **While Docker does not answer**, a notice says so and has `Try again`. An unknown branch offers no Start, Wake or Stop. On a sleeping or stopped branch they are disabled, with the reason in the tooltip.
- After a failed wake, `Start manually` comes before `Wake`.
- **Restart** in the menu acts on every container that runs or should run, then on the local servers. A finished command and a service that the last start left out stay as they are.

**Keyboard and semantics.** A repository is a `section` labelled by its `h2`, a branch an `article` with an `h3`. Every control has a `data-key` that names one control of the page. After a poll the focus and the open menu go back to the same key. A menu whose row went out of the window closes. When an action takes its own button away, the focus goes to the button that takes its place. A button with an action on its way shows a turning ring, is `aria-busy` and stays focusable.

### The page of a branch

```
Environments > acme-web > fix/login
o fix/login   o Running   / Seed failed   fix-login.localhost [copy]       [restart][stop][...] [Open App]
Overview   Logs   Variables 3   Runs 4
( ! Database seed failed   npm: not found                                       [View log] [Retry seed] )
+ Memory   up 35 MB ----------+ + CPU   of one core ----------+ + Disk ----------------------------+
| 214 MB   (the last hour)    | | 5.1 %   (the last hour)     | | 251 MB   (volumes | images)      |
+-----------------------------+ +-----------------------------+ +----------------------------------+
Services   3 in Docker
[n] app   node:22       o Running   :29077 [copy]     1.6 %    90 MB  __/    [logs][restart][stop][...]
+ Last start   / Failed at seed   run 12, 4 min ago, 10 s   [View run] + + This environment --------+
|  o---------o---------o---------/ - - - - o                           | |  mode, worktree, links    |
|  prepare   up        seed      ...                                   | |  sleep when idle  [switch]|
+----------------------------------------------------------------------+ +---------------------------+
```

`#environment/PROJECT` opens from the name of a branch in Environments, from Repositories and from the menu of the Mac. It has a head of its own in place of the page head, and Environments stays marked in the sidebar.

- **Head**: the way back to Environments and to the repository, the node in the colour of the branch, the name, the state with its reason and its problem, the address, and the actions of the row. The first action that waits for a person is the filled button, or `Open App` when the branch only runs. The others are icons.
- **Overview** starts with the notices of the branch and its warnings. Then come memory and CPU of the last hour, in the colour of the branch, and the disk: its volumes and its share of the images. An image that other branches use too counts in equal parts. Until Docker counted the sizes for the first time, the card says `Measuring…`, or that Docker gave no sizes, because 0 MB is a size. The services are the rows of Environments, with the CPU and the memory of each one. There a local app says only its PID and how long it runs, so no row has two numbers for its memory. The last row has the steps of the last start and what the environment is: mode, worktree, other links, and a switch for auto sleep while the branch is awake.
- **Logs** (`/logs`, or `/logs/app` for one service) has one line per row: time, service, text. A pill for each service has the number of its lines, and a local app has a laptop. `Find in logs` hides the other lines and marks what it found. The level leaves warnings and errors, or errors only. The page keeps the newest 2,000 lines, by their time. The foot says if it follows, how many lines there are, and that secrets stay masked.
- **Variables** (`/variables`, or `/variables/app` for one service) starts with what differs from the project: the value of the project, the value here with its field, and the service. A flag has a switch with the word that the app gets. Under it comes what is the same, with the place that it comes from. The pills and `Find a variable` narrow both.
- **Runs** lists the last 20 runs: what a run did, who or what asked for it, its result, its steps and its times. The filters are `Starts`, `Live` and `Failed`. One without a run does not show.
- **A run** (`/runs/12`, or `/runs/12/seed` for one step) has its steps on a line, each with its command and its time. The log of the step to look at is open: the one that failed, stopped or runs now. One sentence under it explains exit 126, 127 and 137. A step that was skipped says why. The run that a notice of the branch is about has the action of the notice in its head: `Retry`, `Retry seed` or `Resume`.

**A step is a node.** Done is a dot in the colour of the branch, open is a grey ring, and the step that runs now turns. A failed one has a red ring with a stroke through it, an interrupted one an amber ring. A word says the same.

**A run that runs now** is read every 1.5 s, and its log stays at the end. A person who scrolls up or has the focus in a log keeps it open and in place.

**A line to look at** has the tint and the text colour of `attention` or `failed`: its text names a level, it is an answer 5xx, or it belongs to the stack under an error. The page reads that from the text, so it can be wrong, and the words are always there. The log of a step uses the same colours.

**Follow** is the place at the end of the logs. A person who scrolls up pauses it and stays at their line, and the foot counts what came since. The switch or a scroll to the end follows again. The file of a local app has no times: its last line has the time of the file, a new one has the time when it came, and the others have none. A page that nobody sees reads nothing. When it shows again it reads the last lines, and the reader is still at theirs.

**Find** marks at most 4,000 places, and 100 in one line. A line with more shows without the other marks.

**Hidden logs.** While stackfork does not know the value of a secret, a card takes the place of the lines: the names, their references and states, what a check alone does not solve, and `Check secrets`. It stays until the logs are there. When only the log of one service can have a value that nobody knows any more, one line in its place says so, with what to start again.

**A change of a variable** is a draft until `Save`. Its row says `not saved`, the tab has an amber dot, and a bar at the foot has the number of the changes, their names, `Discard` and `Save and restart app`. One save takes the changes of every service, stores all of them or none, and restarts those services only. A service that does not run gets its values at its next start, and the bar says so.

- `Reset` goes back to the project, `Remove` takes away what the project does not have, and `Undo` takes back a draft. `Reset all` is for what shows. No dialog asks: nothing happens before `Save`.
- `Change` gives a variable of the project a value here. A flag changes at once, a text gets its field.
- Drafts stay while a person looks at other pages, and the browser asks before it closes the page. New values from the server go around them.
- A value that cannot be stored says why in its row, and `Save` waits. A refusal of the server is in the bar. When a service does not start again with its new values, its run opens.
- A hidden value is eight dots, and a password in an address is `****`. A name that looks like a secret is refused, with the way to Settings.

**Nothing to show.** The two charts say why they are empty: nothing runs, the first sample did not come, or nobody knows the state. The numbers over them count only what runs now, and one that leaves out a service without a reading says so: `without db`. An address of an environment or a run that is not there any more says so, with a link to the list. A page that comes late says `Loading…`, and never keeps the buttons of another run meanwhile.

**Up to 940 px** a service and a run have two lines each. Up to 720 px a variable has its name with what to do, its value here, and then the value of the project with the service.

### The question before an action

```
+----------------------------------------------------------------+
| Reset feature/invoices?                                    [x] |
| The environment of acme-web starts again from zero, ...        |
| GOES AWAY                                                      |
|  [db]     Database     sf-feature-..._pgdata   its data is lost|
|  [box]    Containers   app, db, cache          built again     |
| STAYS                                                          |
|  [folder] Code         .worktrees/feature-...  not touched     |
|  [key]    Secrets      NPM_TOKEN               kept            |
| ( [lock] macOS asks you once more. ... )                       |
+----------------------------------------------------------------+
| To keep the data, use Stop.                  [Cancel] [Reset]  |
+----------------------------------------------------------------+
```

`Reset`, `Reset from main` and `Remove` ask, because a volume goes away. `Free` and `Preview` in Disk ask for the same reason. A stop asks when it takes along more than its button says: a service that the plan stops with others, and the proxy.

- **What goes, then what stays.** Each line says what it is, which one, and what happens to it. The databases come first. What nobody can get back is in `attention`. A volume without a name has the service that it belongs to.
- **Two questions before data goes.** A page cannot prove that a person clicked, so macOS or Windows asks once more, in a window that names the volumes. The dialog says so before, then `Waiting for macOS`, and closes with the yes. On another system it has the command for a terminal in place of the button. `Free` has only the first question: no branch has what goes, and a terminal frees the same without one.
- **A group has a line for each environment** (`Preview` in Disk): the repository, the branch, how many volumes it has and how much they hold. A warning, such as `4 of them run now`, is above the list, because the list can be long. The foot says how much that frees. The window of the system names them once more, the first twenty when there are more. They go one after the other. One that is busy stays, and the dialog says so. When one fails, the others go all the same, and the message names it.
- **A no is no failure.** `Cancel` has the focus when the dialog opens, and `Escape` cancels until macOS asks. After a no in the window of macOS a toast says that the branch keeps its data. Something that went wrong before the yes shows in the dialog, and a person can try again.
- **No question without a reason.** A stop that takes nothing along happens at once. An answer that needs more than 400 ms has a dialog that says that it reads.
- After the yes the state of the branch is `Resetting…` or `Removing…`, on every page and in the menu of the Mac. Its other buttons are off until the end, also the ones that need no Docker.

The server writes the dialog (`GET /fragments/ask`) from what is there at that moment. It reads again what goes before the window of macOS opens, and once more before it deletes: one more volume, or another branch in the checkout, stops it. A stop of a service or of the proxy looks again too. When it would take more along than the dialog said, it changes nothing and says so. `Free` takes only the volumes that the dialog counted, and `Preview` only the environments that it named, each with the volumes that it counted. Each one has a last look before its turn: it stays when it left its group, because somebody started it, it sleeps, or its checkout is back. While a run of the branch is in progress there is no question, only a sentence that says so.

### Start a branch

```
+----------------------------------------------------------------+
| Start a branch                                             [x] |
| It gets its own ports, database and address. ...               |
| Repository                                                     |
| [ acme-web                                                 v ] |
| Branch                                                         |
| [ Find a branch                                              ] |
| [ : chore/deps       not checked out               3 d ago   ] |
|   : docs/readme      not checked out               6 d ago     |
|   o fix/old          stopped                       1 w ago     |
|   ( spike/search     sleeping                wakes instead     |
| Run the app in ( Container | Hybrid )  Sleep after 30 idle min |
| ( Will open at   acme-web-chore-deps.localhost )               |
+----------------------------------------------------------------+
| Creates .worktrees/chore-deps     [Cancel] [Start chore/deps]  |
+----------------------------------------------------------------+
```

One dialog for every place that starts a branch: the button of Environments, `+` and the menu of a repository, and the menu of the Mac (`#start-a-branch`). With no repository named, it has the one of last time. When every branch of that one runs, it has the first repository with a branch to start.

- **Only what can start.** The branches that run are not there. First the ones without a worktree, the newest commit first, then the worktrees that never started, the stopped ones and the sleeping ones. A repository that nobody set up has the way to set it up in place of its branches.
- **The keyboard is enough.** The focus is in `Find a branch`, the first match is chosen, and `Enter` starts it. A branch that the search hides never starts. After a start that failed, `Enter` tries the same branch again. When that one is not in the list any more, nothing is chosen.
- **It says what will happen.** The address, what the start creates or uses, and the name of the branch in the button.
- **The mode is for one start.** It shows only when the plan of that branch has both, and another one than the usual says `Only this time`. A branch with an environment shows its own auto sleep. For a new one the browser remembers the last choice. A hybrid start turns auto sleep off, as the switch says, because a branch with local apps cannot sleep. A sleeping branch has both already.
- **The dialog waits, then the row does.** It says what happens until the environment is prepared: `Creating .worktrees/chore-deps…`, or that macOS asks about a command. What fails before that shows in the dialog with the same choices, because there is no row yet that could say it. Then it closes, and the row of the branch has the steps. From the moment that the run begins, `Cancel` is `Close`, and the start goes on without the dialog.

The server writes the dialog (`GET /fragments/start`) from the last scan and from what runs at that moment.

### Set up with your agent

```
+----------------------------------------------------------------+
| Set up acme-docs with your agent                           [x] |
| Your agent reads the project once and saves how it starts, ... |
| (*) Claude Code                                                |
|     Opens in a new Terminal window, in the repository          |
| ( ) Codex                                                      |
|     Opens in a new Terminal window, in the repository          |
| ( ) Copilot CLI                                                |
|     Not installed on this machine                              |
| What it checks with you                                        |
| o----------- o----------- o----------- o                       |
| Starts it    Migrates     Seeds once   Signs in                |
| > Prompt it will run                             [Copy prompt] |
+----------------------------------------------------------------+
| Saved in .stackfork, inside the ...     [Cancel] [Start setup] |
+----------------------------------------------------------------+
```

One dialog for every button that sets up a repository, or verifies one that has a setup already.

- **Each agent says what happens.** It opens, it is not on this machine, or a rule of `agentRules` keeps it away from that folder, in the words of the rule. The first one that can open is chosen, and `Enter` starts it.
- **A person can read it before.** `Prompt it will run` has the whole prompt. `Copy prompt` is for an agent that is not in the list, and it is the filled button where none can open.
- **The window says the rest.** The dialog waits until the window is there, then it closes, and a toast says which one opened. Nothing takes a window back that is on its way, so `Cancel` is `Close` until then. What went wrong shows in the dialog, and a person can try again.

The server writes the dialog (`GET /fragments/setup`) from the agents that it finds at that moment.

### Search or run a command

```
+------------------------------------------------------------------+
| (?) inv                                                    [esc] |
|  ENVIRONMENTS                                                    |
|  (o) feature/invoices  acme-web               o Running  [enter] |
|  ON FEATURE/INVOICES                                             |
|   ^  Open the app  acme-web-feature-invoices.localhost           |
|   =  Show logs                                                   |
|   @  Restart  3 services                                         |
|   #  Copy the database URL  db on :27452                         |
|  BRANCHES WITHOUT AN ENVIRONMENT                                 |
|  (.) chore/invoice-pdf  acme-web, 3 d ago                [Start] |
+------------------------------------------------------------------+
| [up/down] move  [enter] open  [cmd enter] open the app    Finds… |
+------------------------------------------------------------------+
```

One field for what a person knows by name: a branch, a repository, a port, a place or an action.

- **Each word has to fit**, in any place: `acme inv` finds `feature/invoices` of `acme-web`, and `27452` the branch whose service has that port. The row says what was found when the name does not: `db on :27452`. A name that begins with the text comes first, then one with a part that does (`feature/INVoices`), then the rest. In a tie what runs comes first, then the newest.
- **Nothing typed**: what runs or needs a look, then the views and two commands.
- **On BRANCH** has the actions of the row, the logs, the variables and the addresses of the databases. It shows when the text means one branch: the only one that it finds, or the one whose name fits better than the others. What the branch waits for comes first, and `Stop` comes last.
- **What takes data away is not there.** Reset, remove and free stay behind their menus.
- **A choice is a click on the button of that action**, so it asks the same question first, and the same toast says how it went. A branch without an environment opens `Start a branch` with that one chosen, because a start has a mode and a sleep. A repository that nobody set up offers `Set up`.
- **The keys**: the arrows go round, `Enter` does what the row says, and `⌘ Enter` opens the app of a branch. The keys open the dialog from every view, but not over another dialog.
- **An older list runs nothing.** While the answer for a text is on its way, the rows of the text before are faint, and neither a click nor an arrow works in them. An `Enter` right after the text waits for its answer and runs the best row at once. One more letter takes that back.

The server finds and writes the rows (`GET /fragments/palette`). It takes the last look at Docker when that is ten seconds old at most, and the last scan, so that typing waits for neither. There is one request at a time, and the last text has the last word.

### Processes

```
Processes   (All 5)(Running 2)(Stopped 1)(Finished 1) | (Problems 1)                         [sort]
2 apps use 295 MB of memory and 5.8 % of one core. Each number adds up the process tree of the app.
      PROCESS              STATE               PORT     ENVIRONMENT          PID    CPU    MEMORY
v Running 2
[pc]  web  hot reload      o Running, 26 min   :27183   o main  acme-api     48213  4.2 %  187 MB  [logs][restart][stop][...]
v Problems 1   Servers that ended by themselves or do not answer.
[pc]  web                  / Exited 1 at 11:02 :27191   o chore/vite  acme-api                     [Start][logs][...]
> Finished 1   Commands that ended. They never count as a problem.                           Clear
```

`#processes` has everything that stackfork runs outside Docker: the local apps of every branch. A branch that nobody looks at shows here that its server ended. The number in the sidebar is how many run.

- **Groups**: `Running`, then `Problems`, `Stopped` and `Finished`. A problem is a server that ended by itself or does not answer, by the rule that makes a branch `Partial`. An app that a person stopped, or that stopped together with something that it needs, is in `Stopped`. So is a server whose container does the work now, and an app that ended without a record. The tooltip says why. A command that ended is in `Finished`, whatever its exit code. That group is closed until somebody opens it, and `Clear` takes its rows off the list.
- **A branch that is gone** can leave an app behind that still runs. It is here too, and it can only stop and then leave the list.
- **A row** has the name and its reload tag, the state with its time, the port, the branch in its colour with its repository, the PID, the CPU and the memory. Its actions are the ones on the page of the branch. In `Problems` the button has the word `Start`. What nobody measured is a dash. The port of a server that does not answer now is grey, and an app that never opened its port shows none.
- **The line over the table** adds up what runs. An app counts with every process that it started.
- **Filters and order.** One pill per group, and `Problems` last. The one that is on shows its group open. The sort menu has `Environment` (the order of Environments), `Memory`, `CPU` and `Name`, inside each group.
- **Nothing yet.** Without a local app the page shows what container mode and hybrid mode put where, with the way to Repositories and the command.
- Up to 1400 px the PID goes away. Up to 940 px the branch has a line of its own under the name, and the CPU goes away. Below 720 px a row has three lines and the menu. With names in the sidebar the last two come earlier, at 1108 and 915 px.
- **Remembered in the browser:** the groups (`stackfork:procs:GROUP`) and the order (`stackfork:procs-sort`).

### The page of a repository

```
Repositories > acme-web
[=] acme-web   o 3 of 4 running   ~/code/acme-web            Live [switch] [...] [+ Start a branch]
Branches 6   Startup   Resources   Configuration
( All 6 )( With a worktree 4 )( Other branches 2 )                       Fetched 2 h ago  [Fetch]
     BRANCH                  STATE              LAST RUN           SYNC          LAST COMMIT
|  o main                    o Running          o Succeeded        up to date    2 d ago    [Show][...]
|    main checkout                                run 44, 2 h ago
\--o fix/login               o Running          / Failed at seed   2 ahead       1 h ago    [Show][...]
|    .worktrees/fix-login    / Seed failed        run 12, 4 min ago
:..o chore/deps              o No environment   No run yet         no upstream   3 d ago    [Start][...]
     no worktree
```

`#project/NAME` opens from the name of a repository. `/startup`, `/resources` and `/configuration` are its other tabs. It has a head of its own, and Repositories stays marked in the sidebar.

- **Head**: the way back, the stack, the name, what its environments do together, the path, the switch of live mode, the menu and `Start a branch`.
- **What waits for a person** is under the tabs, the same on each of them, one notice for each thing: nobody set it up, a plan that cannot be read, a start that would be refused, host steps that nobody trusts here, live mode that paused.
- **Branches** has every branch, drawn as in Environments: the main checkout, the worktrees, and on a dotted line the ones without an environment. The button starts or wakes a branch where nothing runs, follows a run, or shows the page of the branch. A branch without an environment opens `Start a branch` with that one chosen. What live mode or a cleanup says of a worktree is under its row.
- **Startup** draws a start from its first step to the address of the app. `Container | Hybrid` chooses the mode, and `Last run of` the branch whose last run is on the drawing. What that run took is a solid line in the colour of the branch. The rest is dotted: the other answer to a question, and everything after the step that failed. A card has the place of its step, its command and one state. A click opens its panel: where and when it runs, how long it took, who trusts it, the log when it failed, its last three runs, and the way to the page of the run. The other mode is dimmed beside it, and a click goes there.
- **Resources** starts with one sentence. Memory is stacked by branch, and CPU has a line for each, over 15 minutes, one hour or six. A mark says when a branch started, stopped or fell asleep. Then come the disk of each branch and the five heaviest services. The trunk and four branches have a colour of their own here. More than that is one grey group.
- **Configuration** has a row for each thing: what it is, what it is now, and how to change it. They are the entry, the default mode with the trust, how an edit reaches each app, live mode with its cleanup, the secrets and the startup steps.

**Live mode** is `Off`, `Live`, `Reconciling…`, `Paused`, or `In another dashboard`, which disables the switch. To turn it on asks in macOS first, and to turn it off does not. When it pauses, a notice has the reason and `Resume`. A run of live mode that failed raises one toast, and one that succeeded none. A worktree that it could not update says so under its row: `Behind, not updated` or `Branch switched`.

**A cleanup** is for a worktree whose pull request merged. The setting says if stackfork does nothing, suggests it or does it after some hours. The notice under the branch, here and in Environments, has `Clean up` and `Keep`. It counts the ignored files that go too, and macOS asks with the names of all of it. A worktree that is not ready says why.

**Secrets** are names, references and a status: `Resolves`, `Missing`, `Locked`, `Unavailable`, `Error`, `Not checked`, or `Shell only` for one that only a terminal can see. No page has a field for a value. `Set value…` opens a dialog of the system. The button of a row is what it waits for: `Map…` for a name that the repository needs and nobody mapped here, and `Set value…` for an item that has no value.

**Steps that nobody recorded**: stackfork reads them from the files. Startup draws them, and the panel of a step says where it comes from.

**Up to 940 px** the panel of a step comes from the foot of the window. **Up to 720 px** a row has its state and its last run under the name, and the drawing of Startup is one column.

### Repositories

```
Repositories  (All 5)(Running 2)(Live 2)(Not set up 1)             [find][sort][Rescan]
      NAME              STATE              LIVE              WORKTREES  OTHER BRANCHES  LAST COMMIT
[=]   acme-web          o 3 of 4 running   [switch]          4          2               4 min ago    [Start...][...]
      ~/code
[=]   billing-api       o Stopped          [switch] Paused   1          5               2 d ago      [Start...][...]
      ~/code/finance
[=]   acme-docs         o Not set up                         1          0               5 d ago        [Set up][...]
      ~/code
```

One row (56 px) for each repository that the scan finds in the folders of Settings. The whole row leads to its page.

- **State**: the words of the head of its page. What runs or needs a look comes first, and the tooltip counts the rest. A repository that nobody set up says so before it says `Stopped`, because no branch of it can start: `Not set up`, or `Setup unverified` when nobody verified the steps. `Ready` has no environment yet.
- **Live**: the switch of live mode, with `Paused` beside it. A repository that nobody set up has none.
- **Button**: `Start…` opens `Start a branch` with that repository chosen. `Set up` opens the dialog of the agent, and the first one is the filled button of the view.
- **Menu**: `Fetch`, `Copy path`, and `Verify with your agent` or `Set up with your agent`.
- **Filters**: `All`, `Running`, `Live` and `Not set up`, when they have something to show. `Find a repository` looks in the names, the folders and the branches. A row that is there for a branch has that branch as a tag.
- **Order**: what runs first, then the newest commit. The sort menu also has `Name`, and `Folder` with a heading for each folder. The browser remembers it (`stackfork:repos-sort`).
- **Rescan** reads the folders and every repository again. The button is busy until the scan ends, and a toast says how many repositories there are. Without it the list is some seconds old at most.
- **Nothing to show**: no folder yet, with the field of the first step of Environments and the command. No repository in the folders, with `Change the folders`. No match, with `Show all`.

**Up to 1100 px** the other branches and the last commit go away, and **up to 940 px** the worktrees. With names in the sidebar that comes earlier. **Up to 720 px** a row has the state under the name, then the switch or `Set up`, and an arrow. The rest is on its page.

### Settings

```
Settings                                       ~/.config/stackfork/config.json [copy]
Folders                    [=] ~/code   4 repositories                         Remove
What it is for             [ ~/work                ][Add folder]
-------------------------------------------------------------------------------------
Scan                       Skip folders named (archive x) [       ][+]  Levels deep [6]
-------------------------------------------------------------------------------------
Resume after a restart     [switch] On
```

A row for each thing that a person decides for this machine, as Configuration has for a repository: what it is on the left, what it is set to on the right. A change is saved at once. When the server refuses it, its row says why, and the control goes back to what is set. The fields to type in are no part of what a poll writes.

- **Folders**: one line for each, with how many repositories it has. It says `Scanning…` until the scan was there, and `Not on the disk` when the folder went away. `Add folder` is the filled button.
- **Scan**: the names that it skips, as tags with a cross, and how many levels deep it looks.
- **Resume after a restart** is the switch of the engine card.
- **Addresses**: how a new environment is named, with an example beside it.
- **Secrets**: every one that this machine maps, with the path of the repository or of the folder that uses it. `Check all` reads each reference one time, and only one check runs at a time.
- **Appearance**: the theme, as the button in the title bar.

**To add a secret** has the look of a question. Its value goes to a new item of the keychain, or it is where a reference says, such as 1Password. stackfork names the new item after the repository and the secret, and no other secret has it: two repositories with one name never share a value by accident. When the keychain does not say if it has an item with that name, nothing is mapped. It gets its value in a second step, `Set value…` or `Not now`. The field of a reference is empty at first and wants the whole reference, so the server refuses a value that somebody pastes there by mistake. **Unmap** shows the name, the reference and who uses it, and removes only that one.

**Up to 720 px** the left is over the right.

### Disk

```
Disk   18 of 34 GB used by Docker                  Measured 3 min ago [again] [Free 11.6 GB]
[ 11.6 GB                    ][ 6.4 GB         ][ 16 GB                                    ]
(#) Can be freed now   (=) Stays: images, volumes, containers   ( ) Free

What takes space   Free keeps every volume with a name, ...
KIND                                           SIZE
[box]  Build cache                             9.6 GB        All of it can go         [Free]
[...]  Images without a tag                    1.8 GB        All 3 can go             [Free]
[db]   Volumes without a name                  222 MB        2 of 3 can go, 210 MB    [Free]
[...]  Other images                            4.6 GB        Kept

Environments you can remove   Preview shows what would go, ...
WHICH                                          ENVIRONMENTS  COMMAND
Stopped                                        2   900 MB    stackfork prune --stopped [copy]
```

- **Head**: how much of its disk Docker uses. From 85 % it has a triangle and the colour `attention`, from 95 % `failed`. Then when that was measured, a button that measures again, and `Free` with what it frees, the filled button. It goes away when nothing can go, or while Docker does not answer.
- **Bar**: the whole disk in three parts, each with its size. A part without a place for its size has it in the legend, and so does every part on a phone.
- **What takes space** always has the same six rows, first the three that can go. The sizes are the ones that Docker counts. The build cache has only what no image has too, because the rest does not go with it. A row says how much of it can go, or `Kept`. When the kinds leave out 2 % or more of what is used, one more row says so: logs, for example, are in none of them. Where Docker does not know a size, the row has `Not known`, or `210 MB or more`, and never `0 B`.
- **Free** on a row takes one kind. The build cache and the images go at once, because Docker makes them again. A volume without a name was made by Docker for a container that is gone, and nobody gets its data back, so the question comes first. It counts the volumes of that moment, has their size only when all of them were counted, and no other volume goes. Docker marks such a volume. One without the mark counts as a volume with a name, whatever its name looks like. The button says `Freeing…` until the end, and the other ones wait.
- **Environments you can remove** has the scopes of `stackfork prune`: how many environments, how much goes with their volumes and images, and the command with a button that copies it. A layer that another image has too stays, so it does not count. `Preview` is a question about each of them. A scope without environments has no `Preview`. The proxy stays, also when everything goes: the next environment needs it. An environment with a local app that runs is only in `Everything`.
- **Nobody waits for Docker.** A measure starts a small container, and a count goes through every volume, which takes many seconds on a machine with a lot of them. Both run in the background, every five minutes at most, again after something was removed, and the measure of an almost full disk every 30 s. The head says `Measuring…` only to a person who asked, or when nothing is known yet. When Docker had no answer to the last look, the rows stay, and the head says so with their age. Both rest while every environment sleeps. Before the first count the rows have `…` in place of a size. When there is none, the page says why, with a button that asks for it.
- **Over every other view** a notice says that the disk is almost full, with `Open Disk` and `Free`. One count an hour is enough for it.

The place that the page has chooses the layout, and not the window (`@container disk`). With less than 620 px a row has its size beside the name, and what can go or the command under it. The names of the columns are for a screen reader then.

### The menu of the Mac

A panel under the icon in the menu bar (`desktop/macos/Sources/Stackfork/MenuView.swift`), 360 px wide, on `overlay` with a `line-strong` border. Its colours are the ones of `tokens.css` (`Swatch.swift`, which a test compares), its typeface is Geist and its icons are SF Symbols.

- **Head** (48 px): the logo, how many environments run, and the settings.
- **Engine** (30 px, `raised`): Docker and the proxy. A notice shows above it, or in its place, when something is wrong with the whole: `The dashboard stopped` with `Restart dashboard` and `Show log`, or `Docker does not answer` with `Open Docker` when the Mac has only one app for it.
- **Tree**: the repositories, the branches, the order, the fold and the words of Environments. `GET /api/environments` sends them and the app decides nothing. A row has 32 px, and 48 px when a second line says what is wrong.
- **Commands** (30 px each, `raised`): `Open dashboard`, `Start a branch`, which opens the dialog there, and `Quit stackfork`.

A row shows its buttons under the pointer or the keyboard: Start or Wake with their word, Open App and Stop as icons. `More actions` shows when the branch has an action without a button, and opens a menu of the system. When the name of the branch needs the space, the word of the state goes away. Its shape stays, in the text colour of the state, because the dot colours have too little contrast alone. A click opens the page of the branch in the dashboard (`#environment/PROJECT`). The secondary click has every action that the menu can do. Restart, a run in progress and a cleanup are in the dashboard only.

The arrows go through the lines, and through the buttons of a line. Return chooses, Escape closes, and the place of the keyboard has a 2 px ring in `focus`. The focus belongs to a command and not to a place: when its button goes away, the row has the focus. A tree that is too long for the screen scrolls.

The icon is the stack of a repository. It gets an `attention` dot only when the dashboard does not come back by itself: it gave up, or the app has no helper to start it. The app asks for the branches only while the panel is open, so it cannot say with the dot that a branch failed.

## Elevation & Depth

Three layers: `canvas`, `raised`, `overlay`. Only what floats has a shadow. A row under the pointer does not change, its buttons do. In Repositories it does, because all of it is a link. The backdrop of a dialog is `backdrop`, without blur.

**The Hairline Rule.** Rows are separated by a 1 px `line`, regions by `line` on `chrome`. Never a coloured border on one side of a row or a notice.

## Shapes

| Token | Value | Usage |
|---|---|---|
| `xs` | 4 px | Tags, chips, small buttons, menu items. |
| `sm` | 6 px | Buttons, inputs, service tiles. |
| `md` | 8 px | Notices, menus, cards, toasts. |
| `lg` | 12 px | Dialogs. |
| `full` | 9999 px | Filters, dots, switches. |

## Components

| Component | Class | Notes |
|---|---|---|
| **Button** | `btn`, `btn-primary`, `btn-ghost`, `btn-danger`, `btn-small` | 30 px, or 26 px in a row. An icon goes before the word. |
| **Icon button** | `icon-btn`, `icon-btn-line` | 28 px with an `aria-label` and a `title`. With a line in the row of a branch, without one elsewhere. |
| **Sidebar item** | `side-item` | Icon, name, count. `aria-current` marks the view. |
| **Engine card** | `engine-card`, `engine-pop` | See Shell. |
| **Filter** | `pill` | A dot, a word, a count, `aria-pressed`. |
| **Repository** | `tree`, `repo` | In Environments with its branches, and in Repositories as one row. |
| **Branch** | `twig`, `fork-0` to `fork-4`, `node-on`, `node-sleep`, `node-off` | `fork-N` sets the colour (`--fork`), on every page. |
| **Service** | `svc` | A row under a branch. |
| **Process** | `proc` in `procs` | A local app in a group of Processes. It has the actions of a service. |
| **State** | `state`, `g` | A shape of the sheet and the word. |
| **Tag** | `tag` | A fact about a branch. A button when it opens something. |
| **Notice** | `notice` | One line: icon, title, detail, actions on the right. Tones `attention` and `failed`. It goes next to what it is about. |
| **Fold** | `fold` | The line of the stopped branches. |
| **Menu** | `menu`, `menu-item` | Fixed next to its button, under it or above it, and inside the window. A longer one scrolls. Danger items last. |
| **Toast** | `toast` | Bottom right, at most three, over the navigation of a phone and the bar of a tab. A success goes away after 5 s (`role="status"`). A failure stays until dismissed (`role="alert"`). |
| **Log line** | `ln` in `logs-box` | A box in `well` that scrolls by itself and takes the height that is left. |
| **Tabs** | `tabs` | Links under the head of a page, with a count. `aria-current` marks the one that shows. |
| **Step** | `run-dot` in `run-line`, `run-dots` and `run-steps` | A node of a run: `data-node` is `done`, `failed`, `stopped`, `busy` or `open`. |
| **Setting** | `set`, `set-now` | A row of Settings and of Configuration. |
| **Segments** | `segmented` | Radio buttons side by side: the mode, the theme, the store of a secret. |
| **Dialog** | `modal` | `<dialog>`, with the head, the body and the foot of a Question. |
| **Table** | `disk-table` | Rows of 56 px with a tile, a name and a note, in columns with a header. It becomes a list when there is no place for columns. |
| **Question** | `ask` in `modal` | Before an action, and for a secret. Lists of lines, then what comes next, and a foot in `raised` with a hint and the buttons. The body scrolls, the foot stays. |
| **Agent** | `agent` | A radio button that takes a card of two lines: the agent, and what happens. |
| **Choice** | `pick` | A radio button that takes the whole row: a branch in the dialog that starts one, with its node, state and age, or where to use a secret. |
| **Switch** | `switch` | `role="switch"`, for what is on or off at once: the proxy, live mode, resume after a restart. |

## Motion

`duration-fast` 120 ms for colour, `duration-base` 180 ms for menus and toasts, `duration-slow` 240 ms for dialogs and Activity. `ease-out` is `cubic-bezier(.23, 1, .32, 1)` for what enters.

What moves: a menu and a popover (scale from 0.97), a dialog, Activity (from below), a toast, the chevron of a row, and the arc of `busy`. What never moves: a change of view, a row that opens, an update from a poll.

Only `transform`, `opacity` and colours, never `transition: all`. Hover effects sit behind `@media (hover: hover) and (pointer: fine)`.

**Reduced motion.** Menus, dialogs and panels fade in 120 ms in place. The arc and the ring stand still.

## Content

English, sentence case, short. A button names its verb, a state is a word, an error names the problem and what to do.

- The names of things: **environment** (a branch with its own stack), **branch**, **repository**, **service**, **local app** (a service that runs outside Docker), **engine** (Docker and the proxy). The CLI and the API say `instance` for an environment.
- Buttons: `Start`, `Stop`, `Restart`, `Open App`, `Wake`, `Start manually`, `Retry seed`, `Clean up`, `Keep`, `Free space`, `Add folder`, `Start a branch`. Never a sentence on a button.
- States: `Running`, `Partial`, `Stopped`, `Sleeping`, `Starting…`, `Resetting…`, `Removing…`, `Changing state`, `Not confirmed`, `Unknown`, `Unhealthy`, `Checkout missing`, `Branch missing`, `Not set up`, `Setup unverified`, `Ready`, `No environment`. Live mode adds `Live`, `Reconciling…`, `Paused`, `In another dashboard`, `Behind, not updated`, `Branch switched`, `PR merged — clean up?` and `Cleanup in N h`.
- A result says what it did to what: `acme-web / fix/login stopped`.
- Counts have real plurals: `1 warning`, `2 warnings`. Times are relative: `just now`, `5 min ago`, `2 h ago`.
- A command is never a label. The label says what it does, and the command is under it or in the tooltip.
- `…` after a label means that something asks before it happens.
- Confirmations say what goes and what stays, before anything is deleted.

## Do's and Don'ts

- Do let the drawing say what runs. Don't add a second place that says it.
- Do show a state as a shape and a word. Don't rely on colour.
- Do keep one filled button per view.
- Do use grey for stopped. Don't spend red on what is not broken.
- Do put a notice next to the thing it is about.
- Do keep the focus across polls. Give every control a `data-key`.
- Do name icon buttons with an `aria-label`.
- Do let a row take two lines at 390 px. Don't let the page scroll sideways.
- Don't add a second renderer. The server writes the rows.
- Don't add a glow, a gradient, a blurred backdrop or a coloured left border.
