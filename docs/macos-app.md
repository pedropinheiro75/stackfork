# Stackfork for macOS

`Stackfork.app` is a menu bar app for macOS 14 or later. It runs its own dashboard and opens it in a window. Its menu shows your repositories and their branches as the dashboard does, with the same states and reasons. It needs no installed CLI. Press Control-Option-Command-S (`⌃⌥⌘S`) anywhere to show the window.

## Install the app

1. Download `stackfork-app_<version>_darwin_universal.dmg` from the [Releases page](https://github.com/pedropinheiro75/stackfork/releases). To build it yourself instead, run `scripts/build-macos-app.sh <version>` from the root of a clone (Xcode and Go needed); it writes the DMG and a `.sha256` file to `dist/macos-app/`.
2. Open the DMG and drag `Stackfork.app` to Applications.
3. If macOS refuses to open the app, clear the quarantine attribute:

   ```sh
   xattr -dr com.apple.quarantine /Applications/Stackfork.app
   ```

4. Open Stackfork, then click its icon in the menu bar. The menu shows your environments, or `No environments yet`.

The app is signed ad hoc and is not notarized.

## Use the menu

- Point at a branch to see its buttons: **Start** or **Wake**, **Open App** and **Stop**. **More actions** has the ones without a button, such as **Start manually**. A secondary click on the branch lists them all.
- Click a branch to open its page in the dashboard.
- Press the arrow keys to move, Return to choose and Escape to close.
- When a repository has more than three stopped branches, they share one line. Click the line to see them. The branch that the others fork from, and a branch that needs attention, keep their own lines.
- An amber dot on the icon means that the dashboard cannot run. The menu says why and what to do: restart the dashboard, or install the app again.

## Run it with the CLI

Choose **Open at Login** under the gear of the menu to start the app after you log in. This works only when the app is in `/Applications` or `~/Applications`.

The app and a `stackfork dashboard` started in a terminal can run side by side. They share the same state, and only one of them watches your instances at a time.
