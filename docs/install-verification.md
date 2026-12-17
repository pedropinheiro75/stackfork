# Verify the CLI download

Both installers accept stable versions such as `v1.2.3`. They check the archive
against the SHA-256 in the release. This detects a damaged download. Someone
who can replace both files can also replace that checksum.

To require a digest obtained through a separate trusted channel, save the
installer locally, review it and set both the version and the archive digest.
Use the archive for your OS and processor.

```sh
STACKFORK_VERSION=v1.2.3 STACKFORK_SHA256="$trusted_digest" sh install.sh
```

```powershell
$env:STACKFORK_VERSION = 'v1.2.3'
$env:STACKFORK_SHA256 = $trustedDigest
$env:STACKFORK_NO_PATH = '1'  # optional, leave the user PATH unchanged
.\install.ps1
```

The installers leave the first launch to you. Keep operating system protections
enabled. If macOS blocks the binary, check its provenance or build from reviewed
source.

For offline tests, run `sh scripts/install-test.sh` and
`pwsh -NoProfile -File scripts/install-test.ps1`. Both use local fixtures and a
temporary destination. Run the PowerShell test in a separate process because it
sets process environment variables.
