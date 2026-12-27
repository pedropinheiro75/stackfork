# Demo media

Everything in `docs/` that the README shows comes from one fake world of example projects:

- `acme-web`: the app in a container, plus Postgres. `main` and `feature-invoices` run, `fix-login` is stopped, and nobody checked out `chore-deps` and `docs-readme`.
- `acme-api`: hybrid mode, with Postgres in Compose and the Vite app on the host.
- `acme-docs`: a repository that nobody set up.

No real project, path or host name appears in a picture. The numbers in **Disk** are made up (`demo-disk.js`), because the real ones would be about your projects. **Free** does nothing there, because it would free your disk.

| File | Shows |
|---|---|
| `../demo.tape`, `../demo.gif` | Terminal demo: `start-env`, a worktree, `urls`, `list`, `down --volumes`. |
| `environments-{light,dark}.png` | **Environments** with both projects. |
| `branch-page-{light,dark}.png` | The page of `feature-invoices`. |
| `hybrid-app-{light,dark}.png` | The page of `acme-api`: the database in Docker, the app on the host. |
| `startup-{light,dark}.png` | The **Startup** tab of `acme-api`. |
| `resources-{light,dark}.png` | The **Resources** tab of `acme-web`. |
| `variables-{light,dark}.png` | The **Variables** tab of `feature-invoices`, with three values of its own. |
| `search-{light,dark}.png` | The search with the text `inv`. |
| `disk-{light,dark}.png` | **Disk**. |
| `first-run-{light,dark}.png` | A dashboard that somebody opens for the first time. |
| `set-up-{light,dark}.png` | The dialog that sets up `acme-docs`. |
| `start-a-branch-{light,dark}.png` | The dialog **Start a branch**. |
| `two-branches-{light,dark}.png` | **Environments** with the text `acme-web` in **Find a branch**. |
| `demo-world.sh` | Builds the world, runs it and takes it away. |
| `shoot.sh` | Takes the pictures. |

## Take the pictures again

Do this when a change alters how a page looks.

You need:

- Go and Git;
- Docker with Compose, on the machine that takes the pictures;
- Node.js 22.12 or later, or a version 20 from 20.19 on, with npm and a network for `npm ci`;
- curl;
- [agent-browser](https://github.com/vercel-labs/agent-browser).

Run the commands from the root of the repository. The world lives in `DEMO_TMP`, a directory that must be new or empty. It has its own state, config and proxy (port 8099). Its containers run on your Docker, next to your own.

1. Build the world, start its branches and open two dashboards, on ports 8765 and 8766:

   ```sh
   export DEMO_TMP=/tmp/sf-demo
   docs/screenshots/demo-world.sh build start dashboard newcomer
   ```

2. Send requests to the apps for 15 minutes, so the charts have a line:

   ```sh
   docs/screenshots/demo-world.sh traffic
   ```

3. Take every picture in both themes, or only the ones that you name, such as `shoot.sh disk search`:

   ```sh
   docs/screenshots/shoot.sh
   ```

4. Look at each picture. When it shows something else than before, change its text in the three READMEs too.

5. Take the world away, with its containers, volumes, images and proxy. When something of it cannot be removed, the script says what and keeps the rest:

   ```sh
   docs/screenshots/demo-world.sh destroy
   ```

The terminal demo also needs vhs, ttyd and ffmpeg, and a world from `demo-world.sh build`:

```sh
vhs docs/demo.tape
```
