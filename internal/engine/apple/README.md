# Apple silicon VM integration test

Exercise the guest control protocol in a disposable Linux VM. This test is
opt-in. It runs on an Apple silicon Mac with Virtualization.framework, the
Swift compiler, Go and cpio. It compiles a temporary launcher and gives that
launcher an ad hoc signature with the virtualization entitlement. It adds no
certificates, login items or trust settings.

Supply the uncompressed Linux arm64 kernel as `Image` and the four uncompressed
kernel modules listed in the test. Use Debian's arm64 installer kernel and
matching modules from linux-image-6.12.117+deb13-arm64. The test checks every
input against its pinned SHA-256 digest and never downloads anything.

```sh
STACKFORK_VM_INPUTS="$input_dir" go test -tags enginevm -count=1 -v ./internal/engine/apple
```

The guest has two virtual CPUs, 512 MiB of RAM, a console, entropy and one
virtio socket device. It has no network, shared directories or persistent
disk. Go runs as PID 1. The test exchanges authenticated status messages,
requests shutdown and waits for the guest to power off. It never starts a
container or uses the active Docker context.

The throwaway initramfs contains a random key used only for this run.
The test removes the initramfs as soon as the first status reply arrives.
A forced termination of the test process can leave its private temporary
directory behind. This delivery method is suitable for disposable tests only.
