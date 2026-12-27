// The disk of the demo world: what Docker says about a made-up machine. The numbers of a
// real one are about the projects on it. The branches of the demo have their real sizes.
//   node demo-disk.js DOCKER STATE ARGS...   the real client, the folder of the branches
"use strict";
const { execFileSync } = require("child_process");
const { readdirSync } = require("fs");
const [docker, state, ...args] = process.argv.slice(2);
const size = 40e9, used = 18e9;

if (args[0] === "run") { // df -Pk / in a container
  const kb = (bytes) => Math.round(bytes / 1024);
  console.log(`Filesystem 1024-blocks Used Available Capacity Mounted on\noverlay ${kb(size)} ${kb(used)} ${kb(size - used)} ${Math.round(used / size * 100)}% /`);
} else if (!args.includes("-v")) { // the size of all images together
  console.log(JSON.stringify({ Type: "Images", Size: "6.4GB" }));
} else {
  const real = JSON.parse(execFileSync(docker, args, { maxBuffer: 1 << 28 }));
  const branches = readdirSync(state).filter((name) => name.startsWith("sf-"));
  const ours = (name, next) => branches.some((branch) => name.startsWith(branch + next));
  const times = (n, make) => Array.from({ length: n }, (_, i) => make(i));
  const volume = (i, more) => Object.assign({ Name: String(i).repeat(64), Labels: "com.docker.volume.anonymous=", Links: "0", Size: "105MB" }, more);
  console.log(JSON.stringify({
    Images: real.Images.filter((i) => ours(i.Repository, "-") || i.Repository === "postgres" && i.Tag === "17").concat(
      times(3, () => ({ Repository: "<none>", Tag: "<none>", Containers: "0", SharedSize: "0B", UniqueSize: "600MB", Size: "600MB" })),
      times(8, (i) => ({ Repository: "example/" + i, Tag: "latest", Containers: "0", SharedSize: "0B", UniqueSize: "90MB", Size: "90MB" }))),
    Containers: [{ Size: "48MB (virtual 1GB)", Labels: "", Mounts: "" }],
    Volumes: real.Volumes.filter((v) => ours(v.Name, "_")).concat(
      volume(1), volume(2), volume(3, { Links: "1", Size: "12MB" }), { Name: "example_data", Labels: "", Links: "1", Size: "1.5GB" }),
    BuildCache: [{ CacheType: "regular", InUse: "false", Shared: "false", Size: "9.6GB" }],
  }));
}
