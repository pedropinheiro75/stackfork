# Changelog

All notable changes to this project are documented here. Format loosely
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

- `stackfork engine serve-hello` is an experiment for Apple silicon. It opens a private socket on which one `docker run --rm hello-world` runs one published version of the official image in a disposable Linux VM. You supply the three image files, and Stackfork checks them against fixed digests. It downloads nothing, and `stackfork up` still uses Docker.

- `stackfork engine serve-job` is an experiment for Apple silicon. It opens a private socket on which one `docker run --rm` can run one fixed test job in a disposable Linux VM. It needs a trusted local build and pinned kernel files, and it accepts no other image. It changes no Docker context, and `stackfork up` still uses Docker.

- The dashboard has a new layout, in both themes. **Environments** (before, Instances) draws each repository as a stack: `main` is its trunk, and every other branch forks from it in its own colour. A row has the state, the services, the memory and the actions of a branch, and opens to show each service with its port.

- The sidebar has the names and the counts of the views. Repos is now **Repositories** and Clean up is now **Disk**. Links to `#instances` and `#cleanup` still work.

- A card in the sidebar shows Docker and the proxy. It opens a switch that starts and stops the proxy, and one that resumes environments after a restart.

- A status bar shows the last result. **Activity** lists the results since the page opened.

- An open page says when the dashboard does not answer. After an update of stackfork it loads the new version by itself.

- Environments has a filter for each state and one for **Problems**, in place of **Running only**. More than three stopped branches of a repository share one line that opens.

- A button shows that its action is on its way and takes no second click. After the action, the keyboard focus stays on the row.

- **Reset** and **Retry** in the list now work for a worktree outside `.worktrees`, and two repositories with the same folder name no longer mix. `list --json` and `/api/instances` have the path of the repository in `repo`.

- The macOS menu has the same tree as the dashboard, in both themes, in place of a list with submenus. A branch shows its buttons under the pointer, and a click opens the dashboard at that branch. The arrow keys, Return and Escape work. An amber dot on the icon says that the dashboard cannot run.

- Each branch has a page of its own, with an address (`#environment/PROJECT`). Click the name of a branch in the dashboard, or a branch in the macOS menu. **Overview** has the memory and the CPU of the last hour, the disk, the services and the last start. **Logs** has the lines of every service. **Variables** has what each service gets. **Runs** has the last 20 runs, and each run shows its steps with their logs. The page takes the place of the panel that showed a log. A run that restarts local apps because the proxy changed is a **Restart** there, and no longer a **Start**.

- The logs in the dashboard now follow the containers and the local apps, with the time and the service of each line. They have a search and a filter by service and by level, and mark warnings and errors. Before, they were the last 200 lines, read once. `GET /api/logs` now answers with one JSON object per line.

- The variables of a branch are now a tab of its page, in place of three dialogs. It shows what differs from the project, and under it everything else with the file that it comes from. You can change variables of several services and save them once. The password in an address that you saved shows as `****`, as the ones of the project do. `POST /api/env` now takes `{"project": "NAME", "services": {"app": {"set": {"NAME": "VALUE"}, "unset": ["NAME"]}}}`.

- **Reset**, **Reset from main** and **Remove** now show what goes away and what stays, with the names of the volumes, before macOS asks. After the yes, the state of the branch is **Resetting…** or **Removing…**, also in the macOS menu. **Stop** asks first when the plan stops other services too, and so does the switch of the proxy when local apps restart or a sleeping branch no longer wakes from its address.

- The question before a reset, a removal or a cleanup now also names the volumes without a name that a container has. Docker deletes them too, and before nothing said so.

- A reset and a removal now delete only what you agreed to. They stop when Docker has one more volume by then, or when the checkout is on another branch. Before, **Reset** on the row of a branch that its checkout had left deleted the data of the branch that was there.

- `stackfork down --volumes --forget` now refuses while a run of the environment is in progress, and no run can begin before it is done.

- A start that waits for the removal of its environment now begins with a new one when the removal ends. Before, it could fail with `no such file or directory`.

- **Processes** is a new view with every app that runs on this machine and not in Docker, for all branches: its state, port, branch, PID, CPU and memory. A server that ended by itself is under **Problems**, also in a branch that you do not look at. You can stop, start and restart an app there, open its logs, and clear the commands that are done.

- **Start a branch** is now a dialog, in place of a way into Repositories. It finds a branch, and says what the start creates and the address that the app will have. You can choose the mode of this start, and let the branch sleep when it is idle. A hybrid start turns auto sleep off. A start that fails before the branch has a row says why there. The macOS menu opens the same dialog.

- A service that your project builds now has the logo of what its Dockerfile starts from, and says `node:22-alpine` in place of the long name that stackfork gives to its image. The question before a removal now also calls the volume of a database that you build, such as Postgres with an extension, a database.

- Two branches of one repository can now start at the same time from the dashboard.

- The dashboard now starts a branch whose worktree somebody made in the meantime. When the folder of a worktree is gone, the error names the command that helps.

- A start no longer goes on with another branch when somebody switches the checkout while it fetches the upstream or waits for a secret. It says so and starts nothing, and a reset deletes nothing. A start from the dashboard also refuses a checkout that was switched, emptied or replaced before.

- The page of a repository now has four tabs. **Branches** has every branch with its state, its last run and where it is against its upstream. **Startup** draws the steps of a start, with the last run of the branch that you choose. **Resources** has the memory, the CPU and the disk in the colours of the branches, and the heaviest services. **Configuration** has the entry, the default mode, live mode and the secrets. Links to the page from before still work. `GET /api/project` now sends only what Startup reads: the secrets, the variables and the settings are not in it any more.

- **Repositories** is now a list with one row for each repository: its state, live mode, how many branches it has and its last commit. A click opens its page, which has what the panel of a row had. There are filters for what runs, what has live mode on and what is not set up. A search looks in the branches too, and says which one it found. **Rescan** says when it is done. The name of a repository in **Environments** also opens its page.

- For a repository whose startup steps nobody recorded, **Startup** now says where each step comes from.

- A folder that you add, remove or skip in **Settings** now shows in the list at once. Before, you had to come back to the page.

- **Settings** has the new layout. A change is saved at once, without a Save button, and a refusal shows in its row. A folder that is not on the disk any more says so. The theme is there too.

- **Check all** in **Settings** checks every secret that this machine maps, and reads each reference one time.

- **Add secret** now makes a new item in the keychain and names it for you, or takes a reference, such as one of 1Password. On the page of a repository, a secret that it needs and nobody mapped has **Map…**, and one without a value has **Set value…**. **Unmap** is there too. It first shows what the secret points to and who uses it, and removes nothing when that changed meanwhile.

- **Disk** has the new layout and says what takes the space of Docker: the build cache, the images, the volumes and the containers. Each has its size and how much of it can go. The environments that you can remove say how much they hold.

- **Free** in **Disk** can take one kind alone. It also asks before it removes volumes without a name, because nobody gets their data back. Before, **Free space** removed them without a question.

- **Set up with your agent** has the layout of the other dialogs, and is there at once with the agents of this machine. When a terminal does not open, it says why. Before, it said `exit status 1`.

- A rule of `agentRules` in `config.json` now also holds for a repository that is the folder of the rule. Before, it held only for the repositories in that folder, and the agent could open there.

- A folder in **Settings** can now be a repository itself. Before, the dashboard had it in the list and then refused every action on it, such as **Start** and **Fetch**, and Settings did not count it.

- A dashboard without an environment now leads to the first branch in three steps: pick the folder that holds your code, set up a project with your agent, and start a branch. The next step opens by itself, also when your agent is done. Before, the dashboard opened Settings, and nothing said what came after the folder.

- **Repositories** now asks for the first folder itself, in place of a way into Settings.

- On a narrow page, a screen reader now says the names of the columns of the secrets in **Settings**. Before, they were gone there.

- **Search or run a command** is new: a field in the title bar, and `⌘ K` (`Ctrl K` on Windows and Linux) in every view. It finds a branch, a repository or a port by a part of its name, and does what you choose: open the app, show the logs, start, restart or stop, or copy the URL of a database. It also goes to a view, starts another branch and changes the theme. What deletes data is not there.

- `Escape` in a dialog that waits for the dashboard now closes it for good. Before, an answer at that moment could open it again without its text, or begin an action that has no question.

- **Preview** in **Disk** now asks in the page. It names each environment of the group, with the data that is lost. Then a window of the system names them once more, and only those go, one after the other. One that changed since the question stays. Before, that window had the text of `stackfork prune`, cut after 1500 characters, and the environments of that moment went.

- **Free** and `stackfork doctor --free-space` remove a volume without a name only when Docker itself marked it so, which it does since version 23. Before, a name of 64 hexadecimal digits was enough, and a person can give a volume such a name too.

- `stackfork prune` now takes the volumes without a name along with the containers that have them, and counts them. Before, they stayed, and nobody could tell whose they were. `--keep-volumes` still keeps every volume.

- `stackfork prune --stopped`, `prune --orphaned`, `gc` and **Disk** now leave an environment alone while a local app of it runs, as they do while a container runs. When you remove such an environment, its local app stops first, and one that does not stop keeps the environment in the list. Before, the app could go on, and stackfork did not know it any more.

- **Disk** and `stackfork prune` now count for an image only the layers that no other image has, because the others stay when it goes. Before, the images of twenty branches counted each shared layer twenty times. Where Docker does not know that size, `prune` says `at least`.

- To remove an environment now also removes the images that stackfork built for it, in the dashboard and with `down --volumes --forget`. Before, only `prune` did, and they took space for ever.

- `down --volumes`, a removal and a reset now also delete the volumes that only an older snapshot of the environment had. The question named them already, but they stayed. A volume that comes while the command works stays, and the command fails and names it.

- The question before a removal, a reset or a cleanup now also names a database that `clone-db` copied before the first start. Before, it said that there were no volumes, and the copy went all the same. `stackfork prune` counts that volume and takes it too. Before, it stayed.

- To remove an environment while another command uses it, such as `clone-db`, now fails after two seconds and says why. Before, it waited, and then deleted what that command had written.

- An environment whose snapshot is damaged or gone can be removed now. Before, it stayed in the list, and only `prune` could remove it.

- A dashboard that closes while it measures the disk no longer leaves a stopped container behind. `Ctrl-C` in `stackfork doctor` did the same. `docker ps -a --no-trunc --filter ancestor=alpine:3.20 --filter status=created` lists containers that may be from before. The ones of stackfork have the command `df -Pk /` or `ping -c 1 -W 2 host.docker.internal`, and they hold no data. The list can also have containers of other programs, so remove only the ones that you recognize.

- `stackfork doctor` and **Disk** count a GB as Docker does, as 1000 MB. Before, the size of the disk was 2 % too small.

- When Docker Compose does not answer, a page that shows secrets now waits ten seconds at most. Before, it waited without an end, and so did a check. The names that Compose has show when its answer comes.

- A branch whose name begins with `detached-` now shows its whole name. Before, the dashboard took it for a checkout that is on no branch.

- Two environments that are prepared at the same time no longer get the same address. Before, two names such as `feat.one` and `feat-one` could both get `app-feat-one.localhost`, and the proxy refused them.

- Stackfork now finds the saved manifests and the hostname reservations in a state directory with `[`, `]`, `*` or `?` in its path. Before, these two scans read the path as a pattern: with `--state-dir 'state[1]'` they missed what was there and could use what was in `state1`. Two branches could then get the same address.

- When the dashboard opens an agent in a terminal, it now removes old launch files only from the state directory in use. Before, with `--state-dir 'state[1]'` it could remove the ones in `state1`, and a `[` without its `]` stopped the cleanup.

- After an action, the dashboard now shows the new state at once. Before, the list could have the old one for some seconds.

- The logs in the dashboard now also mask the values that a container or a local app still has after its secret changed, and a value that is new since a start in a terminal. Before, such a value could show.

- `stackfork logs --follow` and the log of a run now show a line as soon as it is complete, also when the branch has secrets. Before, the end of the last line waited for the next one.

- The output of a command that you run from the dashboard is now in **Activity**.

- When the process of a run dies, `stackfork runs` and the dashboard now count its time until the last line that it wrote. Before, the time went on until the next run.

- The CPU and memory charts now have a gap for the time when nothing ran. Before, a line joined the two ends when every branch of the repository had stopped.

- Two branches of a repository now have different colours on every page. `list --json` and `/api/instances` have the number of the colour in `lane`. Before, all branches of a repository had one colour.

- One rule on the server now decides the state of a branch, the reason and its actions. The dashboard, the macOS menu, `list` and `list --json` (`view`) all show that decision.

- **Partial** now means that something the branch needs is down or does not answer, and says what: `Partial · db is down`. A finished command, a local app that you stopped and a service that hybrid mode replaces no longer count.

- When Docker does not answer, a branch that may still run shows as **Unknown** with the time when it was last seen running. Before, it showed as **Stopped** with a Start button. `list`, `open` and `env` also say that Docker does not answer. `open` still opens an app that runs outside Docker.

- While a run is in progress, the card offers **View run** in place of Start and Stop. A branch whose checkout is gone offers **Clean up** in place of Start.

- The macOS menu now offers **Wake** and **Open App**.

- **Restart** in the menu of a branch now works. It restarts the services that the branch needs and its local servers. Before, it always failed.

- **Start** in the dashboard, `start-env` and `resume` now enable the Compose profiles of the last `up` again, until `down`. **Retry** of a failed `up` repeats its profiles too. Before, they left those services out.

- When live mode rebuilds one service, or a start fails between two `compose-up` steps, Stackfork no longer forgets the other services of the branch.

- The dashboard now discards old CPU and memory readings when a service disappears from a sample or a host process changes. Docker and host services with the same name have separate readings.

- On Apple silicon Macs, `stackfork doctor --guest-check ROOT STATE_DIR` checks the prepared experimental API files without starting a VM or contacting Docker. The separate `doctor --guest-probe` option can start the diskless API trial with a trusted local build and its SHA-256 digest.

- On Apple silicon, `stackfork doctor --guest-prepare ROOT` prepares the pinned experimental API without Docker Compose. It prints a fresh private directory for the trial. Ordinary projects still use Docker.

- On Apple silicon, `stackfork doctor --guest-prepare` and `doctor --guest-check` now report a closed stdout pipe on stderr. `--guest-prepare` also tries to remove the directory that it could not print. Before, SIGPIPE ended the command and could leave that directory in `/private/tmp`. Earlier preparations stay as they were.

- On Apple silicon, `stackfork doctor --guest-status-prepare ROOT` prepares the pinned build status sample without Docker or Git. `stackfork doctor --guest-status-check ROOT STATE_DIR` checks the prepared files. Neither command starts a VM, and the API trial commands refuse this state.

- On Apple silicon, `stackfork doctor --guest-status-create` can store one build record from standard input in the experimental build status sample and read it back. It requires a trusted local build and its SHA-256 digest. Each preparation gets one attempt. If the CLI cannot confirm the write, it now suggests checking the original record with `--guest-status-read`. Docker remains the default.

- On Apple silicon, `stackfork doctor --guest-status-read` can verify that stored build record in a new VM after the writer exits. It uses the same trusted build and digest, works on a private copy of the disk and leaves the original as it was. You can repeat it.

- On Apple silicon, the experimental `stackfork doctor --guest-status-serve` prints one private loopback URL on the saved port and verifies that stored build record in a new VM for each of two visits. It uses the same trusted build and digest. It confirms the result only after both visits. To withdraw the URL, interrupt the command and wait for it to exit. Closing the reader of its output is not enough. If the command is killed, its helper also withdraws the URL and exits. The CLI and the helper bundle must come from the same revision. Docker remains the default.

- On Apple silicon, `stackfork doctor --guest-status-serve` now says when the saved port is busy. Wait for the port or use `--guest-status-read`, which does not need it.

- On Apple silicon, add `--visits N` directly after `doctor --guest-status-serve` to choose one to eight reads before the private URL closes. The default is still two. All reads share the same one-minute session, so eight may not fit. With another number, an older helper bundle is refused.

- On Apple silicon, add `--wait-port` to `doctor --guest-status-serve` to wait up to 35 seconds for the saved port after an earlier session. Put it after `--visits N`, if you use both. The wait is part of the same one-minute session, so less time is left for the reads. Without the option a busy port is still refused at once. An older helper bundle refuses the option.

- On Apple silicon, add `--warm` to `doctor --guest-status-serve` to let reads that follow within one second share a VM. Put it after `--visits N` and `--wait-port`, if you use them. Each read still gets its own challenge and checks, but its reply comes before the VM shuts down. The VM shuts down after one idle second, and the next read at the same URL boots a new one. The last line still needs a clean shutdown of every VM. Without the option each read boots its own VM, as before. An older helper bundle refuses the option.

- On Apple silicon, `stackfork doctor --guest-status-serve` now gives the client up to 20 ms to close the connection after each complete verified reply. A client such as `curl` can then close first, so the next session is less likely to find the saved port busy. It can still be busy, for example after a refused request or a client that waits for the helper to close. Use `--wait-port` for that. The replies, the number of visits and the one-minute session do not change. This needs a helper bundle from the same revision.

- `stackfork doctor --guest-status-record` prepares the record for those commands from a short revision, a build number and a result on standard input. It works offline on every platform and does not check that the build ran.

- On Apple silicon, preparing either guest sample now skips recently closed ports that the guest cannot reserve. Existing preparations keep their saved ports.

- On Apple silicon, `stackfork doctor --guest-idle` can save a sample value on a disposable disk and read it back after two automatic VM shutdowns and wakes. This requires a trusted local build of the experimental API trial. Docker remains the default.

- On Apple silicon, add `--read-url` directly after `doctor --guest-idle` to keep one private read address across both idle shutdowns of that trial. It needs no handoff record and no Docker. Without the option the trial still prints one-use URLs. An older helper bundle refuses the option.

- On Apple silicon, add `--checkpoint-after N` directly after `doctor --guest-idle --read-url` to end that trial after N renewed sessions and keep the sample disk. It needs no handoff record and no Docker. The command closes the port, prints a one-use receipt as its last line and exits. Use `doctor --guest-checkpoint` to check the receipt, resume for one read on a new address or cancel. The trial keeps its time limit. If it ends earlier, it prints `stopped` or fails and gives no receipt. Without the option nothing changes. An older helper bundle refuses the option.

- On Apple silicon, when a `doctor --guest-idle --read-url --checkpoint-after N` trial fails after argument validation, the error now says what to do next: do not repeat the requests, wait for any helper and launcher to exit, and send only the code of a complete `checkpoint` line on stdin to `doctor --guest-checkpoint verify`. Without that line the trial cannot be resumed. The exit status and the output on stdout do not change. A script that compares the whole error line needs the new text. Argument errors and other trials keep their messages.

- On Apple silicon, `stackfork doctor --guest-recoverable` issues a single-use receipt at the second sleep of the experimental API. If the helper dies then, `doctor --guest-recover` can serve the saved value on a fresh URL.

- On Apple silicon, add `--read-url` directly after `doctor --guest-recoverable` to keep one private read address across both idle shutdowns and still get the receipt at the second one. If the helper dies then, `doctor --guest-recover` serves the saved value once on a new address and refuses the old one. If a full pipe blocks one of its lines for three seconds, the helper withdraws the receipt, stops the trial and fails. Without the option nothing changes. An older helper bundle refuses the option.

- On Apple silicon, `stackfork doctor --guest-recover verify` checks that receipt without using it. It does not contact the saved port or start a VM. The later recovery makes every check again. An older helper bundle refuses the option.

- On Apple silicon, `stackfork doctor --guest-recover cancel` gives up an unused recovery receipt before you return to Docker. It saves a permanent stop, keeps the sample disk and does not contact the saved port or start a VM. An older helper bundle refuses the option.

- On Apple silicon, `stackfork doctor --guest-handoff` can take one synthetic value on standard input and serve it after the experimental API wakes. The caller supplies the value and controls the return to Docker.

- On Apple silicon, `stackfork doctor --guest-handoff --read-url` keeps one private read address across idle shutdowns of the experimental API. Add `--recoverable` for a single-use receipt at the second sleep.

- On Apple silicon, add `--checkpoint-after N` to `doctor --guest-handoff --read-url` to keep the sample disk after N sessions. Use `doctor --guest-checkpoint` to check the receipt, resume for one read or cancel before returning to Docker.

- On Apple silicon, `doctor --guest-idle` and `doctor --guest-handoff` with `--checkpoint-after N` now give the client up to 20 ms to close the connection after each complete 200 reply to a PUT or GET and each complete 204 reply to a HEAD. Refused requests skip this wait. When clients such as `curl` close first, their connections no longer keep the port busy for `doctor --guest-checkpoint resume`. A client that waits for the helper to close still gets the whole reply, but resume can then wait for the port as before, up to 90 seconds. Other trials do not change. This needs a helper bundle from the same revision.

- On Apple silicon, the guest helper gives up after three seconds if a full pipe blocks the final line of a receipt check or cancellation. A timeout or write error now fails the command, including checkpoint cancellation. A closed pipe can end the writer with SIGPIPE. Read stderr separately because error messages have no time limit. The cancellation may already be saved.

- On Apple silicon, `doctor --guest-recover` and `doctor --guest-checkpoint resume` no longer hang when a full pipe blocks the private URL. After three seconds the guest helper gives up the last read, saves a stop, closes the port and fails without starting a VM. The receipt stays spent, and a URL that arrives late does not work. The final `stopped` has the same limit, and the command now fails if it cannot print it. Read stderr separately because error messages still have no time limit.

- On Apple silicon, `doctor --guest-idle`, with or without `--read-url`, no longer hangs when a full pipe blocks one of its lines. The guest helper waits up to three seconds in total for the first two URLs and up to three seconds for each later line. Then it stops the trial and fails. The final `stopped` has its own three seconds, and the command also fails if it cannot print it. If the reader has closed the pipe by then, SIGPIPE can end the helper. A URL can still arrive late, so keep it private and do not use it. If `stopped` is missing, check that the helper and the launcher have exited before you remove the files of the trial. This needs a helper bundle from the same revision. Keep reading stderr separately because error messages still have no time limit.

- On Apple silicon, the experimental `stackfork doctor --guest-pair ROOT_A STATE_A ROOT_B STATE_B BUNDLE SHA256 BOOT_INPUTS` runs two prepared API samples in one VM. It stores a random value for each project, restarts the VM and prints one private address for each project on its own saved port. Read the two addresses in the printed order. The replies confirm the saved values without showing them. It requires a trusted local build and two new preparations, and it refuses preparations that another trial has used. An older helper bundle refuses the command. Docker remains the default.

- On Apple silicon, put `idle` before `ROOT_A` in `stackfork doctor --guest-pair` to let the first project sleep after half a second without a visit. The second project answers alone in the same VM. A third private address wakes only the first project and confirms its original value. Read the three addresses in the printed order. The form without `idle` does not change. This needs a helper bundle from the same revision, and an older one refuses the command. It is one scripted trial of the pinned API sample. `stackfork up` does not use it.

- On Apple silicon, put `reopen` before `ROOT_A` in `stackfork doctor --guest-pair` to verify both values of a finished pair again. A new process boots one new VM on a private copy of the saved disk and prints one new private address for each project. It works after both forms of the trial and as often as you like. It never writes to the checkouts or to the saved files, also after a failure. Every reopen reads the same saved state, so it cannot continue the pair or recover an interrupted one. This needs a helper bundle from the same revision, and an older one refuses the command. Docker remains the default.

- On Apple silicon, put `serve N` before `ROOT_A` in `stackfork doctor --guest-pair` to read a finished pair on demand. `N` is one digit from 1 to 4. The command prints one private address for each project and starts no VM until a visit. The addresses take `N` visits in total, in any order. Each visit boots a new VM on a private copy of the saved disk, verifies both values and gets its reply after that VM has shut down. Another request in the meantime is refused and uses no visit. The session ends after 90 seconds, even if visits are left. It never writes to the checkouts or to the saved files. This needs a helper bundle from the same revision, and an older one refuses the command. Docker remains the default.

- On Apple silicon, put `warm N` before `ROOT_A` in `stackfork doctor --guest-pair` to let reads of a finished pair that follow within one second share a VM. `N` is one digit from 1 to 4 and counts the visits to both addresses together. Each visit still verifies both values with new challenges, but its reply comes before the VM shuts down. The VM shuts down after one idle second, and the next visit to the same addresses boots a new one on a new private copy. The last line has its own text, `both saved values verified on two visits in a warm session` for two visits, and still needs a clean shutdown of every VM. The other limits are the ones of `serve N`, which does not change. This needs a helper bundle from the same revision, and an older one refuses the command. Docker remains the default.

- On Apple silicon, put `save` before `ROOT_A` in `stackfork doctor --guest-pair` to finish a pair without a visit. The command boots the VM three times as before, but it then verifies both values itself. It prints no address and only one line, `both saved values verified before the first visit`. After that line you can use `reopen`, `serve N` or `warm N`, and an interrupted reader no longer costs the two preparations. The saved files have the same format, so an earlier version can read them too. A save that fails after it claimed the preparations cannot be resumed or repaired. This needs a helper bundle from the same revision, and an older one refuses the command. Docker remains the default.

- On Apple silicon, put `verify` before `ROOT_A` in `stackfork doctor --guest-pair` to check whether a pair is finished after you lost the result of its trial. The command prints no address and needs no client. It checks the saved files, boots one VM on a private copy of the disk, reads both values itself and prints one line, `both saved values verified on a private copy`. Only exit status zero with that line confirms the pair. It does not tell which command finished the pair. The command never writes to the checkouts or to the saved files and never repeats a save. A pair without a receipt is refused. A failure confirms nothing, even if only the result could not be printed or the private helper copy could not be removed. Correct the cause and run only `verify` again. This needs a helper bundle from the same revision, and an older one refuses the command. Docker remains the default.

- When Docker replaces a container, the dashboard waits for a reading from the new container before showing its CPU and memory.

- The Project page now shows a dash for missing CPU and memory readings and incomplete totals, including just after a branch wakes.

- If the dashboard quits during wake, its replacement now checks the app port before clearing the pending wake. A new visit waits for the port when the services are already running.

- The host proxy now returns HTTP 503 for a new visit when a saved wake route no longer matches the registered dashboard gateway. This can briefly affect awake branches with auto sleep on while the dashboard closes.

- While sleep or wake is pending, `stackfork open` now requires the wake URL even if every container is running. You can still open a service by name.

- The dashboard and `stackfork list` now refresh the service status once if a branch falls asleep or wakes during a Docker check. This keeps the wake link in sync with the branch.

- If Compose and Docker both find no containers for a sleeping branch, the wake URL now asks you to run `stackfork up`.

- Waking a sleeping branch now retries the port check if Docker accepts a connection and closes it before the app starts listening.

- If Docker cannot confirm whether a manually stopped app is running behind a direct host route, `list` now shows `unknown`. `open` and `env` ask you to check Docker.

- After `stackfork proxy reload` discovers an app started outside Stackfork, `list` and `open` now check Docker for that app even when another branch sleeps.

- The dashboard can now restore wake URLs without querying Compose for manually stopped branches while Docker checks are deferred.

- When the dashboard shows **Docker idle**, the disk banner and Project page now skip Docker disk measurements.

- The dashboard watcher skips repeated Git checks while the host proxy can serve sleeping branches from saved state.

- If the saved containers for a sleeping branch have changed, the wake URL now suggests checking the branch and running `stackfork up`.

- `clone-db --from-dump` now refuses a second restore on the same instance while the first is in progress, even with `--replace`.

- `clone-db --from-dump` now requires a regular file and detects gzip even without a `.gz` suffix. Empty files, blank SQL and gzip read errors stop the operation before `--replace` can clear the database.

- `clone-db --from` now checks for work registered by older clients on both instances. A pending sleep or wake blocks the copy until recovery.

- `clone-db --from` can no longer overlap with `run`, `exec` or a dump restore on either instance. Retry the second command when the first finishes.

- `clone-db --from` now reads the source into a temporary archive before clearing the destination. A missing or empty source stops the copy.

- `clone-db --from` refuses to copy a volume into a running, paused or restarting instance, even with `--replace` or `--allow-running`.

- `clone-db --from` now keeps both instances locked during the copy so a manual start cannot change the data midway.

- The dashboard now closes each idle route check so it doesn't hold the host proxy port after a crash.

- The dashboard no longer shows a failed sleep warning when it confirms that every service stopped. The command error stays in the dashboard log.

- A branch can still wake if Compose reports an error before its services finish stopping. Previously the dashboard could lose the wake link when all services still looked healthy.

- The CLI and dashboard now hide the wake link if a sleeping branch loses its HTTP entry or stable port mapping. You can still start the branch manually.

- After changing the app entry for a branch with automatic sleep, `stackfork proxy reload` now sends new visits to the selected service without a dashboard restart.

- After a dashboard interruption, Start now checks whether an earlier automatic stop can still shut down the branch. If so, it asks you to retry after shutdown. Previously Start could report success just before the services exited.

- If the app entry is a probe such as `/health` or `/metrics`, the dashboard and CLI no longer offer it as a wake link. Use **Start** or `stackfork up` to start the branch manually.

- During a partial sleep or wake, the dashboard card offers Wake or Start even if the web service is already running. The project page uses the wake URL for Open App and shows Logs if the URL is unavailable.

- After an interrupted sleep or wake, `stackfork open` now uses the wake URL even if some services are still running. If the URL is unavailable, the command explains what to check. Previously it could send you to a port where the app was down.

- Auto sleep gives Compose time to stop services with long grace periods. Previously the dashboard could interrupt shutdown after 75 seconds and leave dependencies running. A visit that times out during shutdown leaves the stop in progress.

- After a dashboard restart, auto sleep now allows for each selected service's `stop_grace_period` before treating a branch as awake. This keeps a long shutdown from leaving the branch stopped without a working wake URL.

- After an interrupted sleep or wake, the dashboard checks the saved containers without waiting for the idle timer. Once it confirms the branch is running, you can use `stackfork exec` again. If you visit while Compose is still stopping the branch, the proxy can return 503. A new visit after the stop can wake the same containers.

- If the dashboard loses its local wake listener, it now tries to restore branch URLs on the next watcher poll. Running branches get a full idle interval after the listener returns. If a route check fails, the interval restarts when the dashboard confirms the proxy is sending requests through it again. With the host proxy, this also covers branches the dashboard sees routed directly to the app before their first check or during a temporary `stackfork idle active` reservation.

- After a crash, `list`, `open` and the dashboard hide wake links until the replacement dashboard registers its listener and the host proxy confirms the route. Restart the dashboard after upgrading to restore wake links.

- `list` and `open` now withhold the wake URL when the proxy would skip the sleeping branch on reload. The dashboard also hides Wake for these branches. If the idle policy is unreadable, the proxy only routes to a running service confirmed by Compose.

- `idle on` now checks for setup jobs that must finish successfully before it saves a sleep policy. If an existing sleeper depends on a successful setup job, start it manually. The dashboard shows failed sleep and wake attempts on the affected branch.

- Auto sleep now checks every selected service before stopping and verifies the same containers after stop and wake. The dashboard keeps checking Docker while a transition is incomplete. After upgrading, start branches that use profiles or a service subset manually once to record that selection.

- Try a local Go proxy with `stackfork proxy up --host`. When every branch sleeps, the dashboard shows **Docker idle** and skips automatic container checks. Stop the proxy and use `stackfork proxy up --caddy` to return to Caddy.

- Opt in to automatic sleep per branch with `stackfork idle on`. The default delay is 30 minutes. Open the branch URL through the proxy to wake it. The dashboard shows sleep status and RAM per environment. Pin a branch or use `stackfork idle active 60` for an hour of background work. Manual stops disable URL wake. See [idle](references/commands.md#idle) for requirements and limits.
- Proxy reloads now keep `stackfork.localhost` for the first CLI dashboard while it runs, even when the proxy starts later.

- Fixed: a new instance's address cut a folder name at 24 characters even when the whole name fits in a hostname. The worktree `128-account-management-v2` of `cabo-nuxt` got `cabo-nuxt-128-account-management-v.localhost`. It now gets `cabo-nuxt-128-account-management-v2.localhost`. Names are cut to 24 characters only when the label would be longer than 63. Existing instances keep their saved address. To change it, run `stackfork prepare --hostname <name>.localhost`.
- Fixed: the `live` CI job failed because `prepare` refused a repository with no recorded startup plan. The example check scripts now pass `--force` to `prepare` and stop at the first failed command.
- Fixed: an `exec` step with `once: deps` was skipped when `node_modules` was deleted and the lockfile had not changed, so a host app could not start. A host install step now runs again when the checkout has a JavaScript lockfile and no `node_modules` in the step's `dir` or at the checkout root. A Yarn Plug'n'Play project (`.pnp.cjs`) counts as installed. Container steps and other lockfiles keep the hash-only rule.
- The setup prompt ("Learn with your agent") now fits the project. A base text keeps the shared discovery and safety rules. Guidance for Go and for JavaScript or TypeScript is added when `go.mod` or `package.json` is found in the checkout, its direct subfolders, or the subfolders of `apps`, `packages`, `services` and `cmd`. A mixed project gets both. With no known file, only the base text is used. Migrations, seed data and login are no longer required: the agent records a step only for a task the project has.
- Fixed: `stackfork run SERVICE COMMAND` showed Compose's message for the first missing secret variable. It now runs the `secrets` step first when SERVICE lists a secret, the same rule as `start SERVICE`. It prints one line per problem with its fix before any Compose call, and a service with no secret skips the step.
- A new value of a mounted secret file reaches a running container only after `stop` and `start`. `up`, `up --build` and `restart` keep the old file, because Compose does not recreate the container and stackfork keeps no copy or hash of a value to compare. `up` now prints a note with the fix when a service that lists a secret already runs. `references/commands.md` no longer reads as if `up` were enough.
- Fixed: a `${VAR}` in a service's `environment:` that reads the source variable of a Compose secret was empty with only "defaulted to empty" as a hint. `prepare` now says that a secret reaches only a service that lists it, and names two fixes: read the secret file in that service, or give `prepare --secret VAR=env:VAR` to pass the value as `${VAR}` at `up`. A value set in the shell that runs `prepare` never enters `compose.json`; `SECURITY.md` says so.
- Fixed: the agent guard now says why it blocks a command. `env set ... --allow-secret` says that storing a secret-like value is for a person, `env overrides --clear` says that clearing every override is for a person, and a call to a dashboard action endpoint (or a click on its confirmation dialog) says that these are for a person. None of them shows the hint about `stackfork prune` any more; only commands that delete data do.
- Fixed: the guard's check for forged dashboard calls reads globs and shell expansions better. It blocks `/{api,x}/run`, `/ap[h-i]/run`, `/api/$X` and `/api/$(echo run)`, which reach a gated endpoint. It allows brackets in a query (`/api/environment?fields[]=name`), braces around a URL in code, an IPv6 host and globs that cannot spell an endpoint (`/{v1,v2}/health`). An endpoint now matches by whole name, so `/api/runs` and `/api/environment` are no longer blocked. A call such as `curl http://app.localhost/api/$ENDPOINT` is blocked, because the variable can hold `run`. The guard stays advisory; the dashboard's token, Origin and Host checks and its native dialogs are the control.
- Startup recipes can run setup tasks in temporary containers with `learn record step --kind exec --on one-off`. They use the instance's volumes and network without starting the app server. Ordinary `exec` steps still need a running service.
- Setup verification now requires a successful full startup with the same recipe, mode and prepared snapshot. Changed `once` tasks need matching execution evidence; they are not forced on existing data. A container task counts as evidence only when its command reports that it ran to the end, so a prefix that exits early or an entrypoint that ignores the command proves nothing. Older verification records appear as drafts. Prepare the instance, run `start-env`, then repeat `learn verify` after confirming the app works. No database reset is required.
- Fixed: a Redis service with no password got `REDIS_URL=redis://:<password>@HOST:PORT` from `stackfork env`, and host apps and host exec steps received it as is. Clients then sent `AUTH <password>` and failed with `ERR AUTH <password> called without any password configured`. A Redis known to have no password now gets `redis://HOST:PORT`: the official `redis` or `valkey/valkey` image; only service keys that cannot set a password or run anything at start (`ports`, `networks`, `labels` and the like, so no `build`, `entrypoint`, `env_file`, `configs`, `secrets` or `post_start`); no `environment` variable at all; a healthcheck only if it is `redis-cli ping`; no mount other than `/data`; and either no command or `redis-server`/`valkey-server` with only flags that cannot set a password or load one at start (`--save`, `--maxmemory` and the like; not `--appendonly`, which replays the AOF). Anything else keeps the placeholder, as before.
- The CLI installers accept stable releases and check an optional archive digest in `STACKFORK_SHA256`. They refuse to overwrite symbolic links and leave the first launch to you. The shell installer leaves macOS quarantine settings alone.

## [0.2.2] - 2026-11-07

- Branch cleanup recognizes the second squash merge of a stack. When two stacked pull requests are both squash-merged, no commit of the default branch has the second branch's patch identity, so the card said "PR closed without merge". A fourth proof, `merge-tree`, now marks a branch merged when `git merge-tree --write-tree` (git 2.38 or newer) merges it into the default branch with no conflict and the result tree equals the default branch's tree. It writes no object to the repository, and it is not used when the repository config defines a merge driver, or when a path that either side changed has a `merge` attribute (this needs git 2.40).
- Fewer worktrees stay blocked by ignored files in `auto` cleanup. Tool caches and build outputs join the cache folders: `.turbo`, `.yarn`, `.pnpm-store`, `.parcel-cache`, `.svelte-kit`, `.angular`, `.pytest_cache`, `__pycache__`, `.mypy_cache`, `.ruff_cache`, `.gradle`, `coverage`, `dist` and `build`. The same rule applies: only ignored files, only at the repository root or next to a manifest file, never a folder that holds a git repository. Files that stackfork wrote itself no longer count as your work: the Compose and env files in the instance's manifest (only while they are exactly the main checkout's copy after the rewrite of its paths; an edited line makes them yours), `.stackfork/.gitignore` as `learn` writes it, and `.stackfork/knowledge.json` and `knowledge.md` when they equal the main checkout's. A folder such as `.agent-dev/` or `.stackfork/` is not excluded as a whole, so a file of yours in it still blocks `auto`.
- No dead end when only ignored files block a merged worktree in `auto` mode. The card now reads `PR merged — clean up? It deletes N ignored files or folders (you see the list first).` with **Clean up** and **Keep**, the same as in `suggest` mode. The confirmation dialog and `live clean` list every ignored file or folder and their count. The automatic cleanup stays blocked for these worktrees. `live status --json` has a new `ignored_only` field on such a candidate.
- A pull request that the forge shows as merged no longer reads "PR closed without merge" when git cannot prove the merge. The card and `live status` say that the PR was merged and that the branch has work that is not in the default branch. The branch is still not cleaned up: the forge is never a proof. A PR that the forge shows as closed keeps the old text.

- Instance addresses follow a pattern you choose. The new `hostname` setting (`stackfork config set hostname PATTERN`, or **Addresses** in the dashboard Settings) builds the address from `{app}`, `{worktree}` and `{hash}`. The default is `{app}-{worktree}`, for example `acme-web-feature-invoices.localhost`; the old format is `{worktree}-{hash}`. An instance that exists keeps its address, `--hostname` still wins, and a second instance with the same address gets a short suffix.
- `stackfork start SERVICE` works on a service that uses a Compose secret. It resolves the secret references like `up` does and gives the values only to the Compose child, so `stop` then `start` no longer fails with `environment variable ... is not set`. The dashboard's per-service Start checks the secrets first, like Start does, and shows the dashboard message when a reference does not resolve. `stackfork start SERVICE` does the same: it runs the `secrets` step first and lists every problem with its fix, instead of Compose's message for the first missing variable. That step fails a Start only when a service it starts lists a secret, and it prints its lines only when it fails, so `start worker` on a service without secrets works as before.
- A plain `up` and `seed` check the secrets the Compose file uses, like Start does. A name with no reference now fails at the `secrets` step with the fix, not later in Docker.
- `secret ls` and `secret check` without REPO, run inside a worktree, show that worktree's recorded references (source `manifest`) and the other checkouts' as `sibling`, so they agree with what a plain `up` there uses. With REPO and in the dashboard nothing changes.
- A reference that `prepare --secret` recorded and that does not resolve now says how to leave it: give `prepare` a new `--secret NAME=REF`, or run `stackfork secret forget NAME`.
- `env set` with an argument that has no `=` no longer prints the argument back. The error names the expected form, `NAME=VALUE`. A name that is not a valid variable name is never printed back by `env set` or `env unset`, and `env unset` with an `=` answers `env unset: expected NAME`.
- Fixed on Windows: `prepare` sometimes wrote `${npm_token}` into the snapshot where the Compose file says `${NPM_TOKEN}`. Windows names ignore case, so the placeholders for `npm_token` and its alias `NPM_TOKEN` collided and a random one won. Names that differ only by case now share one placeholder, and the snapshot keeps `${NPM_TOKEN}`.

## [0.2.1] - 2026-11-05

- Windows support (new). Releases ship `stackfork_VERSION_windows_amd64.zip` and `stackfork_VERSION_windows_arm64.zip`, and `install.ps1` installs one: `irm https://raw.githubusercontent.com/pedropinheiro75/stackfork/main/install.ps1 | iex`. The offline test suite runs on Windows in CI; the Docker flows are not tested on Windows yet (see the Windows section of `SECURITY.md`). Fixed on Windows: `docker compose config` now gets the system variables it needs (`Path`, `SystemRoot`, `ProgramData`), paths that git prints as `C:/x` are read as Windows paths, `STACKFORK_PROFILE_DIRS` is split on `;`, and the dashboard groups worktrees by `\.worktrees\`.
- New `internal/ecosystem` package: what stackfork knows per language ecosystem lives there, JS/TS first. `learn` and the stale check hash only the parts of `package.json` the scan reads (`scripts`, `packageManager`, `workspaces`). Bumping a dependency or a version no longer marks the knowledge stale; the install step already re-runs when the lockfile changes.

## [0.2.0] - 2026-10-30

First public release.

### Changed

- Host-command URL placeholders follow the proxy. While the proxy runs, `{{url}}`, `{{APP.url}}` and `{{service.NAME.url}}` expand to the portless URL the dashboard opens (for the app the proxy serves and for the service it routes), so a CORS origin such as `UI_URL={{app.url}}` matches the browser's Origin; other apps keep the port form. `proxy up`, `proxy down` and the dashboard's Start proxy and new Stop proxy buttons restart the running host apps whose command uses such a URL, as a `proxy` run per instance. A run in progress skips the instance; an untrusted plan is not restarted and the card warns to restart host apps.
- The dashboard's "Environment · SERVICE" dialog is easier to read. It lists the service's overrides first, as Variable, Project value and Your value, with a reset button per row; the other variables sit under "Show all N variables", read-only, with their origin (secret-like values stay hidden). A boolean shows "true" or "false" beside its toggle. The "OVERRIDE" badge is gone. Reset is pending until Save, with an Undo. The button reads "Save and restart SERVICE" and a "No changes" note explains why it is disabled. A long value wraps in full. The name field suggests the service's variables, and adding a name that exists edits its row.

### Fixed

- A plain `up` (CLI or dashboard) no longer seeds before the plan's install, build and migrate steps. It keeps the seed pending and says so; `start-env` runs the seed at its place in the plan. `start-env` also retries a seed that failed on the same data volume, so the dashboard no longer shows "Database seed failed" for it forever. A seed that succeeded or was marked done never runs again.
- A one-shot job that exited 0 (a migrate service) no longer makes its stack "partial": a host app can read the instance's env and start next to it, and the card shows no "exited" warning for it.
- `resume` also finishes a stack that an earlier resume left half started when the dashboard was forced to quit.
- The dashboard retries a resume it skipped because a run or lock was busy, logs why it skipped an instance, and the cascade watcher keeps its sightings across a busy tick, so a database lost meanwhile is still caught.
- Run cards and the version menu name a `resume` and a `cascade` run.

### Added

- How code changes reach each app. `knowledge.json` has a `reload` list: per Compose service or host app, `hot` (live reload), `restart` (code mounted or on the host, restart after an edit) or `rebuild` (code baked into the image). `learn` proposes it with file:line evidence from the bind mounts, the command, the `package.json` scripts and the Dockerfile `COPY`. `stackfork learn record reload SERVICE|HOSTAPP hot|restart|rebuild [--note TEXT]` records it, and `learn verify` warns while the entry app's mode is unconfirmed. The Instances card shows a quiet chip per service and host app ("hot reload", "restart on change", "rebuild on change") with a tooltip that says what to do after an edit, the Project page lists them under Configuration, and `stackfork status` adds `reload` to a row. The "Learn with your agent" prompt asks the agent to confirm hot reload by editing a visible string and reverting it.
- Resume what was running. Each instance records whether you want it running (`want_running` in its manifest): a whole-stack `up`, `start-env`, `reset` and Start set it; `down`, Stop, and a `stop` that leaves nothing running clear it; `up SERVICE` leaves it alone. When the dashboard starts (the macOS app's too), and again when Docker comes back after two failed polls, it starts every instance that wants to run and has no Compose container running, one at a time, as a `resume` run on the instance's card. It starts only the services the mode's plan starts and never seeds: a pending seed stays pending and the card says so. It skips an instance whose checkout is now on another branch, or that has a run or the instance lock in progress. Your data volumes are kept. `stackfork resume` does the same once from a terminal. `stackfork config set resume-on-start off` (or the Settings page) turns the automatic part off. Only one dashboard per machine watches (it holds `<state>/watch.lock`), so the macOS app's dashboard and a terminal one do not both act.
- Per-project stop cascade. With `plan.stop_cascade` on in `knowledge.json` (`learn record stop-cascade on`) and `depends_on` on host steps (`learn record step --depends-on postgres,api`), stopping a service or host app (`stop`, `host stop`, the dashboard) first stops the host apps that depend on it and prints `stopped postgres and its dependents: api, app`. The rows stay, so Start respawns them. The dashboard also watches for a dependency that vanished without a stop (a removed container): after two checks 15 s apart, with Docker answering and no run or action in flight, it stops the dependent host apps and records a `cascade` run. Off by default; a Docker error never stops anything. The watcher runs in the same loop as resume, after it and never on the tick that resumed; while Docker is out of reach and after a resume it starts over, so a service must be seen running again. A job that exited 0 (no ports and no healthcheck, or awaited with `service_completed_successfully`) is finished, not lost; a server such as postgres that exited 0 is lost. A service the mode's plan does not start (one a hybrid host app replaces) is not watched.
- `stackfork host rm NAME` (and Remove in a host row's menu) forgets a host app that is not running: its record, route and `HostProcs` entry.
- The "N env overrides" chip on the Instances page is a button that lists each override by service and name, with its value (hidden for secret-like names) and a button to that service's Environment dialog.
- `learn` records, per Compose service, whether its own start already runs a migrate or a seed (`startup_migrate` and `startup_seed` in `knowledge.json`, with file:line, and a line in `knowledge.md`). It reads the Compose `entrypoint` and `command`, the Dockerfile `ENTRYPOINT` and `CMD` the service builds, and the scripts they run. The proposed plan and the derived plan then show a note ("migrate runs in the app's entrypoint (file:line)") instead of a second migrate or seed step, and an auto-detected seed no longer runs on top of an entrypoint that seeds or migrates. `learn record step` and `learn verify` warn (never refuse) when an exec step repeats what the entrypoint runs, or when a `once: data` seed starts with the command of a `once: schema` step, and print the fix. The "Learn with your agent" prompt and `references/learning.md` tell the agent to check this first.

### Fixed

- Instances page, failed run card: it names the real command ("Env change failed at step restart-api", "Seed failed", "Reset failed", not always "Start failed") and has a Dismiss button. Dismiss hides that run in this browser; a newer run shows again.
- A host app that never listened on a port and exited 0 (a one-shot task started with `host start`) shows as "Finished · exit 0 at HH:MM" (neutral). It no longer makes the instance partial or adds a "not running" warning. A server that exited, and a non-zero exit, still warn. `host start` and the docs now point agents to `run`/`exec` for one-shot commands.
- A host app whose process lives but whose port does not answer for more than 30 s now shows "Running · not answering on :PORT" (attention), not a plain "Running" or an endless "Starting…". A host app with no port is "Running" while its process lives.
- Workflow canvas: a step's command stays on one line inside its card (cut with an ellipsis, full text in the tooltip), and a decision with one skip branch ("New data volume?") keeps a straight spine: the real branch sits under the pill and the skip line goes around it on the right.
- A secret the Compose source uses but nothing supplies (a top-level `secrets:` entry that a service or its build uses and that has no `file:`, `content:` or `external`, or an `environment:` variable that is unset) now fails the `secrets` step before prepare when no layer holds a reference. The line names the secret, the Compose file and the `secret map` command. Before, the step said "Skipped · no secrets" and `up` failed later with "container … is unhealthy". Such a name also counts as declared: a folder map applies to it and `secret ls` lists it (status `missing`). The step now runs `docker compose config` (read only).
- Project page: clicking a workflow step with a run overlay no longer fires the document's run-a-command handler. The node carried `data-run="failed"`, which posted `failed` to `/api/run` (toast "failed: not a command the page runs") and rewrote the node's text into one run-together line. The node now uses `data-state`. The step panel's failure log opens scrolled to its tail with whole lines, and its Retry does nothing while the Start button is disabled.
- A secret reference borrowed from a sibling worktree no longer fails a Start when it does not resolve here (`step secrets failed: NAME (env:VAR) missing` in a new worktree). The reference is skipped with a note naming the secret and the `secret map` command. A `--secret` flag and the instance's own reference still win.
- `learn record step --modes hybrid` on a plan whose `modes` lack `hybrid` (a scan with no app service writes `container` only) now adds the mode, so `start-env --mode hybrid` no longer fails with "mode hybrid is not supported by this plan". Record the step, then `plan --trust` again.
- `secret ls` and `secret check` in a linked worktree list the names that worktree's own knowledge declares (own, then main, then the newest verified sibling), not only the main checkout's.
- `references/learning.md` shows `learn record step --remove ID`, the real form.
- `host restart NAME` (and the dashboard's restart) runs the current command of the trusted plan's host step for NAME, expanded like `start-env` does, instead of the old recorded one. With an untrusted plan it keeps the recorded command and says the plan is not trusted here.
- In hybrid mode a host step replaces the Compose service of the same name (learn's default host step `app` next to a service `app`): the `compose-up` leaves that service out without an `exclude` (and a hybrid `up` stops one left running from container mode), and `plan` shows it as `exclude`. `env set|unset NAME` acts on the one that runs in the instance's mode, the host app in hybrid, else the container, instead of refusing the name. Container mode is unchanged.
- `config set-mode REPO MODE` on a linked worktree stores the mode under its main checkout, where it is read; before, it had no effect.
- A hybrid `up` stops a service its `compose-up` step excludes when an earlier container-mode run left it running, so it no longer answers next to its host app.
- Removing an instance ("Remove instance and data", `down --volumes --forget`, `prune`, `gc`) no longer loses its secret references. They lived only in the manifest, so the next Start prepared the checkout from its recipe without them (an `npm_token` from `--npmrc`, say) and the app could not install. The references now stay in `kept-secrets.json` in the state directory while the checkout exists, and the next prepare records them again, ahead of a sibling worktree's. Values are never stored.
- `start-env` no longer fails with "already running with a different command" after a plan's host steps were re-recorded: when the plan is trusted here, it stops the running app the safe way (recorded pid and start time, SIGTERM then SIGKILL) and starts the new command, printing `restarting NAME: the plan's command changed`. `up` and the dashboard Start do the same for a running host app that has a plan step (the same command stays "already running"). Untrusted plans and processes stackfork cannot identify are left alone.
- The `once: data` seed now runs at its recorded place in the plan when exec steps (install, build, migrate) sit between the `compose-up` and it, instead of right after the `compose-up`, where it failed on a fresh worktree with no dependencies or built packages. The new-volume decision is still made at `compose-up`. `plan`, the derived plan view and the run's step list show the seed where it runs. A data step right after `compose-up`, an unrecorded seed and a bare `up` behave as before.
- `start-env` no longer ends Succeeded when a host app fails to start. A host step whose app exits while it starts fails its run step, with the redacted log tail; one that declares a `port` or `port_env` and is still not listening when the wait ends fails too (a step with no port keeps the warning). The other host apps still start, then the run ends Failed naming the step and `start-env` exits non-zero.
- `learn record entry` and `learn record link` accept a host app (a `host` step of the plan or a recorded host app) as `--service`, with `--port` defaulting to its allocated port, so a hybrid project can record its real entry. The entry resolves to the host app's URL, `learn verify` probes it and says to start the instance while the app is stopped, and the refusal for an unknown name lists both Compose services and host apps.
- `host start` waits for the app to listen on its port (90 s by default, `--wait-timeout` or `STACKFORK_HOST_WAIT_TIMEOUT`) instead of failing after 10 s with "did not report". On timeout it stops the app and names the app, the port and the redacted last 15 lines of `host-NAME.log`.
- Host app URLs use the instance hostname (`http://<hostname>:<port>`) in `urls`, the dashboard and `/api/instances`, like the container services. `env` keeps 127.0.0.1 for the host-to-container database URLs.
- `up` and the dashboard Start start the host apps of a hybrid instance that are down (recorded command through `host start`, and the plan's host steps without a record when the plan is trusted), as one `host` step each.
- While a checkout's knowledge is a draft (`learn` scanned it, `learn verify` has not run), `up`, `start-env`, `reset` and the dashboard Start no longer run a migrate or seed nobody recorded: an auto-detected seed and a proposed-only plan step are skipped with a `seed not run: setup is a draft; record it with ...` note, recorded as a skipped run step. Recorded steps, verified knowledge and projects with no knowledge behave as before.
- Knowledge verified in any linked worktree now serves the whole repo. A checkout looks for `.stackfork/knowledge.json` in itself, then in the main checkout, then in the newest verified one among the repo's other worktrees (a draft in another worktree is never borrowed). Readiness, `plan`, `start-env`, `prepare`, `up`, `reset`, the entry resolver and the Repos panel agree, and the panel says `from worktree NAME (verified)` instead of `derived — not recorded; run learn`. Borrowed knowledge is read-only. `start-env` copies the untracked files the recorded prepare step names under `.stackfork/` or `.agent-dev/` (env file included, any name that is not a credential name) from that worktree when they are missing, never over an existing file, and prints where they came from. An env file outside those folders is still refused; the message names the file and the source checkout and says to copy it or record a `.stackfork/runtime.env` with learn.
- A stale network endpoint (Docker keeps one after a crash or a full disk) no longer breaks `up` and `reset` with "endpoint with name X already exists in network N". `up` force-disconnects it when N is a network of this project and X is not a running container, says so, and retries once. `down` force-disconnects leftover endpoints of this project's networks whose container is gone and removes the network. Other projects' networks and containers are never touched.
- `prepare` and `up` refuse a repository that was never learned (no knowledge file, adapter, instance or profile reference), like `start-env`; `--force` overrides it for people and the guard blocks it for agents. A draft and an existing instance are not blocked.
- A step with no service, and an auto-detected seed, never run in a web server or proxy image (nginx, caddy, traefik, httpd, haproxy, envoy, openresty). A detected seed no service can run is skipped with a note instead of failing `up`.

### Added

- `stackfork secret forget NAME [CHECKOUT]` removes a recorded secret reference from an instance (manifest and `kept-secrets.json`). The agent guard blocks it like `secret map`.
- Dashboard Project page (`#project/NAME`, linked from each repo name in Repos): header, checkouts with their last run, a read-only startup workflow canvas (Container/Hybrid switch, decisions, host apps that start together, last-run overlay, per-step panel with recent runs and the log tail of a failed step), resources charts (memory, CPU, disk per checkout; sampled from dashboard start, 6 h in memory) and configuration. New read-only routes `GET /api/project` and `GET /api/project/resources`.
- `exec` steps (in a container or `on: host`) take `once: deps`: the step runs on the first start and again when the hash of the project's lockfiles (`yarn.lock`, `package-lock.json`, `pnpm-lock.yaml`, `bun.lock[b]`, `go.sum`, `Gemfile.lock`, `poetry.lock`, `uv.lock`, `requirements*.txt`, `composer.lock`, `Cargo.lock`, at the root and in the step's `dir`) changed since its last success. The hash is stored in the manifest only on success. `learn record step --once deps` records it and the learn prompt asks for the install command.
- Placeholders in the `cmd` of host steps and host exec steps: `{{port}}`, `{{url}}`, `{{hostname}}`, `{{APP.port}}`, `{{APP.url}}`, `{{service.NAME.port}}` and `{{service.NAME.url}}`. They expand per argument in Go right before exec, never through a shell; an unknown one, or an app with no port, fails the step and names it. Every host app of the plan gets a stable port up front, so apps can point at each other and a second worktree no longer collides on fixed ports. The trust hash covers the text as written, so one approval works in every worktree. `plan --expand` (and `expanded` in `plan --json`) shows the values for the current checkout; `learn record step` and `learn verify` warn about a literal `port:`, `--port N` or hostname in a host command.
- Env overrides (`add-env-overrides`): `stackfork env set SERVICE NAME=VALUE`, `env unset SERVICE NAME`, `env overrides [SERVICE] [--json]` and `env overrides --clear [SERVICE]` flip an environment variable of one service of one instance without touching the repository. The values live in `env-overrides.json` (0600) in the instance's state directory and win over `env_file` and `environment`; containers get them through a derived second Compose file, so the snapshot and `config_sha256` do not change, and host apps get them after the instance's environment block. A change recreates only that service (`up -d --no-deps`) or restarts only that host app, as a run of command `env`; `--no-restart` stores it only. Overrides survive `up`, `down` and `reset` (`reset --clear-env` drops them) and go with `down --volumes --forget`. Secret-like names are refused with a pointer to `stackfork secret`; `--allow-secret` is people-only, like `overrides --clear`.
- Host app visibility: each `host` run writes `host-NAME.json` (pid, start time, redacted argv, cwd, port, exit time and code). The dashboard shows host apps with state, pid, memory, CPU, uptime or exit code, and `/api/instances` carries the same under `host`. An instance whose host app is down is `partial` with a warning. `stackfork host ls` prints the same from the terminal.
- Secrets from the dashboard: Settings has a Secrets table of every mapping (repository and folder) with status, **Set value…** and **Unmap**, and an **Add secret** dialog (name, reference, scope: a repository or a folder). Every repository in the Repos panel now shows its Secrets section, with "No secrets" and **Add secret** when it has none. `POST /api/secrets/map` and `/api/secrets/unmap` do what `secret map|unmap` do, take a reference and never a value, and need the dashboard token and Origin check; the guard blocks agents from them. **Set value…** also works for a folder mapping.
- `stackfork down --volumes --forget` removes the instance's state directory after a successful `down --volumes` (`--forget` alone is refused). The dashboard's "Remove instance and data" now runs it, so the card disappears instead of staying as Stopped; a later Start prepares it again. The guard blocks `--forget` for agents.
- macOS app (`add-macos-app`): `Stackfork.app`, a menu bar app that runs its own dashboard (`stackfork dashboard --supervised`), shows instances with **Start** and **Stop**, opens the dashboard in a window and can open at login. `--supervised` listens on its own stable port (`<state>/dashboard/app-port`), prints one JSON ready line (URL, port, token, pid, version) as its first output, registers no `stackfork.localhost` route and exits when standard input closes; it refuses `--port` and `--open` (exit 2). `scripts/build-macos-app.sh VERSION` builds a universal, ad-hoc-signed app and a DMG with a `.sha256` file; the release workflow attaches both. The app is not notarized: clear the quarantine attribute as the README says.
- Folder secret mappings (`add-secret-vault`): `stackfork secret map FOLDER NAME=REF` maps a reference once for every repository under a folder that declares or recorded NAME. A repository's own mapping beats a folder's, a nearer folder beats a farther one, and a folder never adds a name to a repository. `secret ls` shows the source `folder` and the folder it came from (`from`); the dashboard shows both on the reference. The root, your home directory, files and missing paths are refused. The guard still blocks `secret map|unmap` for agents.
- Derived plan (`add-derived-plan-view`): for a repo whose knowledge is missing or has no plan steps, the Repos plan list and `stackfork plan` show the steps a Start would run, from the same code as `start-env` (the implicit `prepare` and `up`, the seed entry, the prepare recipe from the instance, knowledge, an adapter file or a prepared sibling), each with its source, under the label `derived — not recorded; run learn to record it`. A start that would be refused shows the reason instead. Deriving writes nothing and runs no plan step, no Docker and no host plan command (only read-only git queries). The refusal it shows is the one `start-env` prints; `start-env --force` can override it for a project that only needs learn. The "Starts with" recipe line is gone. `stackfork plan --json` adds `derived`, `prepare_from`, `refusal`, `gap` and a `source` on each step.
- Worktree recipes (`improve-worktree-recipes`): a linked worktree that prepares without a Compose file the main checkout's last prepare used gets a warning from `prepare`, `start-env`, `reset` and the dashboard card, naming both lists (never a refusal). `stackfork learn verify` now needs a prepared instance and writes the plan's `prepare` step from it (every `-f`, the `--env-file`, kept `--hostname` and port flags; it may need `stackfork plan --trust` again). `stackfork reset --from-main` rebuilds a worktree from the main checkout's recipe: it checks everything first, moves the worktree's untracked adapter files to `.stackfork-aside/<UTC time>/` inside the `prepare` step (nothing is deleted, tracked files stay), copies the main checkout's files and runtime env and prepares with them. The dashboard offers **Reset from main checkout…** in the card menu, the worktree row menu and the gap warning. The guard blocks `reset --from-main` like `reset`.
- Host exec steps (`add-host-exec`): an `exec` step with `on: host` runs its command on the host, in the checkout or a confined `dir`, with the instance's environment (`DATABASE_URL` and the other URLs `env --with-passwords` prints). Use it for a migrate or seed when only the database runs in a container. It runs without a shell, needs this machine's trust like a `host` step (a plan without `on: host` keeps its hash), is refused before any Docker call when untrusted, and is a recorded run step with a redacted log. A host seed runs once on a new database, after a host migrate with the same `dir`. `stackfork learn record step --on host|container` records it, `stackfork plan` shows it, and a missing-service error suggests it when no service of the stack can run the app. Live mode skips host exec steps. Windows code is built and vetted, not run on a Windows machine.
- App entry and quick links (`add-learn-entry-links`): `knowledge.json` can record the app's `entry` (a Compose service, its container port and an optional path, or `none`) and named `links` (a path on the entry, or another service of the stack, such as `Email` or `API docs`). `stackfork learn record entry` and `learn record link` write them, checked against the prepared instance; `learn` proposes an entry from its own guess; `learn verify` needs a recorded entry that answers one GET on the running instance and probes each link. The proxy route, the inventory's App links, `stackfork urls` and `stackfork open [NAME]` follow the record and fall back to the old guess when none is recorded. Targets stay inside the instance and are outside the trust hash (SECURITY.md). The learn prompt asks the agent to record them.
- Live mode (`add-live-mode`): `stackfork live on|off|status [REPO]` and a **Live** switch in the Repos view keep the running instances of a repository in step with their checkouts. While the dashboard runs, it fetches each upstream, fast-forwards a clean checkout and rebuilds what changed: images for a changed Dockerfile or lockfile, the Compose model for a changed Compose or adapter file, and the schema for a new migration file. Every reconcile is a recorded run with `trigger: live` and its cause. A failed run pauses live mode until **Resume**, a plan with a changed `host` or `prepare` step pauses until you trust it, and no live run removes a volume. Live mode does not run while the dashboard is stopped, and the repository is the only desired state. `learn record live-watch`, `live-ignore` and `fact migration-dir` adjust what is watched. The guard blocks `live on` for agents.
- Branch cleanup (`add-live-mode`): when a worktree's branch is merged into the default branch (proved from the local repository, optionally labeled by `gh`), the Repos view and the instance card offer **Clean up**, which removes the worktree, then the instance with its volumes, then (if set) the local branch. `stackfork live cleanup off|suggest|auto [--grace HOURS] [--delete-branch|--keep-branch]` sets the mode (default `suggest`, 24 hours), and `stackfork live clean [REPO] BRANCH [--yes]` previews or runs one cleanup. **Keep** holds a branch until it gets a new commit. The guard blocks `auto`, `--delete-branch` and `live clean --yes` for agents.
- Environment reset (`add-env-reset`): `stackfork reset [--yes]` throws away one worktree's environment, volumes included, and starts it from zero from the code in the worktree, as a recorded run with the steps `sync`, `secrets`, `down`, `prepare`, `up` (rebuilding images), the plan's schema and data steps and the host steps. It never touches the code: when the checkout is behind and cannot be fast-forwarded it asks before going on with the current code. The CLI lists the volumes and asks `y/N` (refuses without a terminal and without `--yes`). The dashboard has "Reset environment..." in the instance and worktree menus, with a native confirmation naming the volumes. The guard blocks `reset` for agents.
- Secret vault (`add-secret-vault`): `keychain:ITEM` (macOS Keychain, Linux Secret Service, Windows Credential Manager target `stackfork/ITEM`, at most 2560 bytes) and `op://VAULT/ITEM/FIELD` (1Password) references, a machine `secrets` map in `config.json` and secret names in `knowledge.json` (`learn record secret`). `secret ls|check|set|map|unmap` never print or take a value. Every run starts with a `secrets` step that fails before Docker with each problem and its fix. Values go only to the Compose child (`os.Setenv` is gone) and are redacted in logs. The `--secret` flag now accepts only `env:` and `npmrc:` references; `keychain:` and `op://` come from `secret map`. `run` and `exec` redact their output with the values known for the instance. The guard blocks agents from `secret set|map|unmap`, store reads of stackfork items and mapped `op://` reads. The dashboard Repos panel has a Secrets table with Resolves, Missing, Locked, Not checked, Shell only, Unavailable and Error chips, **Check**, and a hidden-answer **Set value…** dialog. Windows code is built and vetted, not run on a Windows machine.
- Every start begins with a `sync` step: it fetches the checkout's upstream, fast-forwards a clean checkout with no local commits, and otherwise touches nothing and warns how many commits it is behind and how to update. A failed fetch is a note, never a failed start.
- `worktree add` for a branch that is already checked out names that checkout and the `start-env` command for it.
- Plan runs (`add-plan-runs`): each `start-env`, dashboard Start, `up` and `seed` is recorded as a run with its steps, states and step logs under the instance's `runs/` directory, the last 20 kept. `stackfork runs` and `runs show [ID] [--step STEP]` read them. The dashboard's Repos list shows the live plan of a start, each instance card shows its last run, and the log drawer reads any step of a run. A recorded `up` and `start-env` merge Compose's stderr into stdout in the step log (and the terminal output), so the two streams are no longer separate.
- Startup plan (`add-learn-plan`): `learn` records an ordered plan of steps (prepare, compose-up,
  exec, host, note) instead of a flat recipe. Check it with `stackfork plan [--mode] [--json]`.
  Hybrid mode (`config set mode hybrid`, `config set-mode REPO hybrid`, `start-env --mode`) runs
  your app on the host and the rest in containers. Host steps run only after you trust them with
  `stackfork plan --trust` or the dashboard's Trust button. `host start|stop|restart|logs NAME`
  runs an app detached and supervised, and `down` stops it first.
- Windows support (`add-learn-plan` slices 2 and 3): host steps, instance locks, the dashboard's
  trust and confirm dialogs, the Learn terminal and the agent guard (Windows paths, `cmd /c` and
  `powershell -Command`) are built for native Windows, and state and config live under
  `%LOCALAPPDATA%`. `env --format powershell` prints PowerShell lines. It is built and vetted but
  has not run on a Windows machine; the limits are in SECURITY.md.
- `doctor` reports a `host apps` warning for a host app whose supervisor is gone but whose port
  still answers.
- A new worktree of a repo that another worktree already runs can be started: `start-env` (and
  `worktree add`) rebuild the recipe from that sibling's prepared instance, copying its untracked
  adapter files and runtime env with checkout paths rewritten (never `.env`, keys or tokens), and
  `ready` now means a worktree is startable. A failed Start shows on the repo row with the CLI command to retry.
- Repo browser (`add-repo-browser`): `stackfork config` (scan roots, excludes, max
  depth in `config.json`), `stackfork repos [--json] [--rescan] [--prompt REPO BRANCH]`
  (repos under the roots with branches, worktrees, instance state and a
  `ready`/`draft`/`unknown` readiness, local git only, mtime-cached),
  `stackfork worktree add REPO BRANCH [--from BASE]` (`<repo>/.worktrees/<branch>`,
  local git exclude, allowlisted adapter-file copy with a credential denylist) and
  `stackfork start-env [CHECKOUT]` (prepare when needed, then up). The dashboard
  gets a Repos tab (search, ready-only, Start, "Set up with your agent", per-repo
  Fetch, copy-only worktree removal), a Settings panel for the roots
  (`POST /api/config`, server-side validation) and `GET /api/repos`
  (byte-identical to `repos --json`); new POST actions `start`, `worktree-add`
  and `fetch` only accept repos and worktrees the scan found under a root.
- `stackfork prune [--orphaned|--stopped|--all] [--older-than DURATION] [--keep-volumes] [--yes] [--json]`
  (`add-prune`): dry run by default (table, groups, disk estimate), typed
  confirmation for running instances or `--all`, exit 1 without a TTY and
  `--yes`. Removes containers, networks, built images, state, routes and
  volumes (unless `--keep-volumes`) of exactly the matching instances, legacy
  `idv-` included; never by name prefix, never `docker system prune`. `gc` is
  now an alias of `prune --orphaned --keep-volumes`. The guard blocks
  `prune --yes`, `prune --all` and `gc --apply` for agents; the dashboard has a
  read-only "Clean up" panel in the header menu (`GET /api/cleanup`).
- The proxy container starts with `--restart unless-stopped` (an existing one
  is updated on the next `proxy up`), and `proxy up` starts a stopped proxy
  instead of recreating it. `status`, `urls`, `doctor` and the dashboard warn
  when routes exist but the proxy is down.
- Agent guard (`add-agent-guard`): `stackfork guard [--tool claude|codex|copilot]`
  blocks a dev server (`bun|npm|pnpm|yarn dev|start|serve`, `nuxt dev`, `vite`,
  `next dev`, `nodemon`) or a raw `docker compose up/start` started directly in
  a stackfork-managed checkout, and allows everything else;
  `stackfork hooks install|uninstall|status` wires it into Claude Code, Codex
  and Copilot CLI (idempotent, existing hooks kept, a backup first).
- `stackfork host NAME [--port N] -- COMMAND...`: the sanctioned host-run path
  (stable port, `env --with-passwords` plus `PORT`/`NUXT_PORT`/`NITRO_PORT`/`HOST`,
  a proxy route while it runs, signals forwarded).
- Global `--instance NAME` on up, down, restart, start, stop, status, urls,
  logs, exec, run, env, open and host; a checkout with no stack now lists this
  repository's instances in other worktrees, and `restart <instance-name>` says
  it is an instance, not a service.
- `stackfork open [SERVICE] [--print]`: the instance's primary app URL.
- `status`, `list` and the dashboard hint `stackfork restart <service>` for an
  unhealthy or exited service (`status` adds an optional `hint` to the JSON row).

- `assets/go/`: an optional Go web app template (mirrors the Nuxt one -
  app + Postgres, `go mod download` entrypoint, optional private-module
  netrc via a Compose secret). `assets/nuxt.compose.yaml` and friends moved
  to `assets/nuxt/` alongside it, so a template's assets live under its own
  runtime rather than flat at the top level. See `references/go-template.md`.
- `stackfork list` / `list --json`: every instance across every checkout,
  from a new `internal/inventory` package shared with the dashboard, so the
  two can never disagree.
- `stackfork dashboard [--port N] [--open]`: a local, read-mostly web page
  (embedded assets, no Node toolchain) showing the same inventory, grouped
  by checkout, with clickable HTTP endpoints, learned-knowledge status and
  warnings. Safe actions only (`up`, `down` with volumes always kept,
  `restart SERVICE`, log viewing, proxy up/down/reload), behind a
  127.0.0.1-only bind, a `Host` allowlist, and a per-process action token.
  Destructive or input-heavy commands (`down --volumes`, `gc --apply`,
  `prepare --reassign-ports`, `clone-db`, `learn`) show up as a command to
  copy, never a button.
- `stackfork restart SERVICE` and `stackfork logs [SERVICE] [--tail N]
  [--follow]`, and a new `internal/redact` package that replaces resolved
  secret values in log output with `[redacted:<name>]`.
- `stackfork env [--format shell|dotenv] [--with-passwords]`: the current
  instance's `DATABASE_URL`/`REDIS_URL`/`MONGODB_URL`, `SMTP_HOST`/
  `SMTP_PORT`, and one `<SERVICE>_URL` per HTTP service (the portless proxy
  URL when routed), for a host-run or hybrid app - `eval "$(stackfork
  env)"`. Reuses the dashboard's own env-block/connection-URL logic; a real
  password only ever appears with `--with-passwords`, and only for a
  literal Compose value, never `--secret`/`env_file`/`${VAR}`.
- `stackfork clone-db --from-dump FILE [--service NAME] [--database NAME]
  [--replace]`: seeds this instance's own running database from a local
  `.sql`, `.sql.gz`, or Postgres custom-format dump, streamed directly into
  the container (never a temp copy on disk). Postgres supports all three
  forms; MySQL/MariaDB gets plain SQL.

### Changed

- `stackfork plan` in a checkout without `knowledge.json` (or with a plan without steps) now prints the derived plan and exits 0; before, it failed with `no startup plan; run stackfork learn first`. A `knowledge.json` that cannot be read still fails.
- The seed is a step of its run: `seed.log` is no longer written, and the seed's output is the seed step's log. A failed seed now stops `start-env`.

### Fixed

- `start-env`, `reset` and `prepare` in a linked worktree copy the untracked adapter files the prepare args name (`-f`, `--env-file`, e.g. `.agent-dev/compose.yml`) from the main checkout when the worktree lacks them, with the sibling recipe's rules (runtime env paths rewritten, no `.env`, keys or token-bearing `.npmrc`, never over an existing file). A missing file that git tracks in the main checkout is refused by name.
- `seed` in a stack that lacks its service says so and names the stack's services and the `learn record step` command, instead of "Specify a service in this snapshot and a command".
- A stopped or exited host app stays as an exited row with Start; `down` forgets it.
- The card's Start on a hybrid instance runs the startup plan, not a plain `compose up`.

### Rewritten in Go

The CLI (`scripts/compose.py`, Python standard library) has been ported to
Go: module `github.com/pedropinheiro75/stackfork`, standard library only,
building a single static binary. Behaviour was ported for parity first
(golden tests comparing the Python and Go `prepare` output on shared
`testdata/` fixtures), then the Python CLI and its tests
(`scripts/compose.py`, `scripts/test_compose.py`, `scripts/test_template.py`)
were deleted once the Go binary reached parity. Tests run offline with
`go test ./...`; `STACKFORK_LIVE=1 go test ./...` adds the Docker-backed
tests.

### Renamed to stackfork, with legacy compatibility

The tool is renamed from `isolated-dev` to `stackfork`
(prefix `sf`, label namespace `io.stackfork`, state directory
`~/.local/state/stackfork`). Existing `idv-`-prefixed instances are not
migrated or renamed: `where`, `status`, `urls`, `list` and `down` still read
`~/.local/state/isolated-dev/` and recognise `idv-` instance names and
`io.isolated-dev.root` labels, so stacks created before the rename stay
manageable without data loss. `RR_DEV_HOSTNAME` is still exported alongside
the new `DEV_HOSTNAME` for existing adapters, but is deprecated in favor of
`DEV_HOSTNAME`.

### Private profiles

Client- and company-specific material (recipes, references, assets) no
longer lives in this repository. It moves to a *profile*: a directory the
user owns outside the repo, selected with `--profile-dir` or
`STACKFORK_PROFILE_DIRS`, or picked up automatically from
`~/.config/stackfork/profiles/`. The CLI never reads profile content; the
agent skill reads the matching reference and follows the profile's
`context.md` if present.

### Synthetic fixtures replace real checkouts in tests

The live and parity test suites now run against synthetic multi-service
Compose fixtures under `testdata/` instead of a local, private checkout, so
`--live`/`STACKFORK_LIVE=1` passes on a machine with no prior project
checkouts.

### Removed

- The Python CLI (`scripts/compose.py`) and its tests (`scripts/test_compose.py`,
  `scripts/test_template.py`). All CLI code is now Go.

### Deprecated

- `RR_DEV_HOSTNAME` environment variable: still set for backward
  compatibility, superseded by `DEV_HOSTNAME`.
