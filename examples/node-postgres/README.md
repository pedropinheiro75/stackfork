# node-postgres example

A small Node HTTP server with one dependency (`pg`) and a Postgres database.
Every request adds a visit to the database and returns the total. Run it from
two worktrees at once and each one keeps its own count.

You need Git, `curl`, [stackfork](../../README.md#install) and a running local
Docker with the Compose plugin. The database password in
`docker-compose.yml` is a sample value. You don't need any real credentials.

## Quick start

Use one terminal for all the steps. If a command fails, fix the error before
you go on.

1. Get a fresh copy in a new folder:

   ```sh
   demo="$(mktemp -d "$HOME/stackfork-demo.XXXXXX")" && cd "$demo" &&
     git clone https://github.com/pedropinheiro75/stackfork.git && cd stackfork
   echo "$demo"
   ```

   The new folder keeps this example apart from your other copies of the
   repository. If you open another terminal later, set `demo` to the printed
   path there.

2. Learn the repository. You do this once, and every worktree uses the result:

   ```sh
   stackfork learn
   ```

   This writes a `.stackfork/` folder at the root. Don't commit it here.
   `learn` only looks for Compose files at the root, so `"compose_files": 0` is
   expected. The next step names the file.

3. Prepare the example:

   ```sh
   stackfork prepare -f examples/node-postgres/docker-compose.yml --hostname node-postgres-demo.localhost
   ```

   Write down the `project` it prints, such as `sf-stackfork-1a2b3c4d5e6f`. The
   cleanup needs this name.

4. Start it:

   ```sh
   stackfork up
   ```

5. Check that the app is ready:

   ```sh
   stackfork logs app
   ```

   Wait for `listening on :3000`. If it isn't there yet, run the command again
   after a few seconds.

6. Make the first visit:

   ```sh
   curl "$(stackfork open --print)"
   ```

   You get `{"visits":1}`. Run it again and you get `{"visits":2}`.

`stackfork urls` lists the addresses. It marks the app's address as `guessed`,
which is fine for this example. A browser can add more than one visit per page
because it also asks for an icon.

## Add a second worktree

Keep the first one running. Create the worktree and prepare it:

```sh
cd "$demo/stackfork" && git worktree add "$demo/stackfork-2" && cd "$demo/stackfork-2" &&
  stackfork prepare -f examples/node-postgres/docker-compose.yml --hostname node-postgres-demo-2.localhost
```

Write down this `project` too. Then start it:

```sh
stackfork up && stackfork logs app
```

When the log shows `listening on :3000`, visit it:

```sh
curl "$(stackfork open --print)"
```

This count starts at 1, whatever the first one says. The two copies have
different ports, containers and databases. `stackfork list` shows both.

## Stop without losing the count

In the folder of either copy:

```sh
stackfork down && stackfork up
```

`down` keeps the database. When the app is ready again, the next visit
continues the count.

## Optional: sleep when idle

Stackfork can stop an idle copy and start it again on the next visit. This
needs the proxy and the dashboard.

**Every environment on this machine shares these two services.** Starting or
stopping the proxy can restart local apps in other environments. A new
dashboard can start environments that ran before a restart. Skip this section
if your other environments must stay as they are.

1. Check whether the proxy already runs:

   ```sh
   stackfork proxy status
   ```

   If you see `"running": true`, go to step 3.

2. Start the proxy, and remember for the cleanup that you did:

   ```sh
   stackfork proxy up
   ```

   It uses port 80 unless you chose another one before.

3. If neither the dashboard nor the macOS app is open, start the dashboard in
   another terminal and leave it open:

   ```sh
   stackfork dashboard
   ```

4. Back in the folder of the copy, save its proxy URL, make a visit and turn on
   sleep after one idle minute:

   ```sh
   url="$(stackfork open --print)"
   curl "$url"
   stackfork idle on 1
   ```

   The URL must not have the app's own port, such as `:20080`. That port
   bypasses the proxy and can't wake the app.

5. Leave the URL alone for a minute or two, until `stackfork list` shows
   `sleeping`. The app and the database are now stopped.

6. Visit the same URL:

   ```sh
   curl "$url"
   ```

   The reply takes longer while the containers start. The count continues from
   where it was. If you get a 503, wait a few seconds and try again.

Run `stackfork idle off` while the copy is awake to turn sleep off. See
[idle](../../references/commands.md#idle) for the limits.

## Clean up

1. Remove each copy by the `project` name you wrote down. **This deletes its
   database.** Skip a copy that you never prepared. If you changed the Docker
   context since the start, change it back first.

   ```sh
   stackfork down --instance FIRST_PROJECT --volumes --forget
   stackfork down --instance SECOND_PROJECT --volumes --forget
   ```

   This works for a copy that is running, asleep or only partly started. It
   also removes the image that stackfork built. If a command fails, fix the
   error it shows and run it again before you go on. `stackfork list` must show
   neither copy.

2. If you added the second worktree, remove it and its branch:

   ```sh
   cd "$demo/stackfork" && git worktree remove "$demo/stackfork-2" && git branch -d stackfork-2
   ```

3. Delete the folder that `echo "$demo"` printed in the quick start.

If you did the optional part, stop only what you started for this example, and
only if no other environment uses it now. For the dashboard, press Ctrl+C in its
terminal. For the proxy, run `stackfork proxy down`. This can restart local apps
in other environments too.

## If something fails

| What you see | What to do |
|---|---|
| `has not been learned yet` | Run `stackfork learn` in the first copy, then `prepare` again. |
| `curl` can't connect, or gets an empty reply | The app is still starting. Check `stackfork logs app`. |
| `curl` can't resolve the `.localhost` name | For a URL with the app's own port, replace the name with `127.0.0.1`. For a proxy URL, use a browser. |
| `Port ... is already in use` | Run `stackfork prepare --reassign-ports`, then `stackfork up`. |
| You lost a `project` name, or deleted a folder too early | Find the copy in `stackfork list`. Check that its folder is in your `stackfork-demo` folder, then use its name in the cleanup. |

## CI check

`ci-check.sh` runs the main steps with the `stackfork` on your `PATH` and real
Docker. It also needs Python 3. It copies the example into a temporary Git
repository, starts two worktrees of it and checks for separate projects, ports
and counts. It doesn't cover the proxy or sleep.

It uses its own state and settings and doesn't change your checkout. It needs a
local Docker and stays with the one it started on. If Docker already has
something with the name or label of a stack, the check stops and leaves it alone.

At the end it removes the stacks it started, also after a failure. It reports
`PASS` only after that worked. If a removal fails, it keeps the state and prints
the commands to finish the cleanup.
