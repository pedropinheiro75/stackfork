#!/bin/sh
# Only synthetic archives, no network or system install.
set -eu
installer=$(cd "$(dirname "$0")/.." && pwd)/install.sh
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
cd "$scratch"
mkdir tools dest
export PATH="$scratch/tools:$PATH" STACKFORK_INSTALL_DIR="$scratch/dest"
export STACKFORK_VERSION=v1.2.3
unset STACKFORK_SHA256
cat > tools/curl <<'MOCK'
#!/bin/sh
set -eu
while [ "$1" != -o ]; do shift; done
case "$3" in
  */checksums.txt) cp sums "$2" ;;
  */stackfork_1.2.3_*.tar.gz) cp fixture.tar.gz "$2" ;;
  *) exit 1 ;;
esac
MOCK
chmod +x tools/curl
case $(uname -s) in Darwin) os=darwin ;; Linux) os=linux ;; *) exit 1 ;; esac
case $(uname -m) in arm64|aarch64) arch=arm64 ;; *) arch=amd64 ;; esac
archive=stackfork_1.2.3_${os}_$arch.tar.gz
sign_fixture() {
  if command -v shasum >/dev/null; then
    digest=$(shasum -a 256 fixture.tar.gz | cut -d ' ' -f1)
  else
    digest=$(sha256sum fixture.tar.gz | cut -d ' ' -f1)
  fi
  printf '%s  %s\n' "$digest" "$archive" > sums
}
reject() {
  if sh "$installer" >log 2>&1; then echo "Unexpected success for $1" >&2; exit 1; fi
  grep -Fq "$2" log || { echo "Wrong failure for $1" >&2; cat log >&2; exit 1; }
  cmp stackfork dest/stackfork
  test ! -e launched
}
printf '#!/bin/sh\ntouch launched\n' > stackfork
tar -czf fixture.tar.gz stackfork
sign_fixture
touch keep
ln -s "$scratch/keep" dest/stackfork.tmp
STACKFORK_SHA256="$digest" sh "$installer"
cmp stackfork dest/stackfork
test -x dest/stackfork
test ! -s keep
test ! -e launched
(export STACKFORK_VERSION='../other'; reject tag 'invalid version')
(export STACKFORK_SHA256=wrong; reject pin 'does not match STACKFORK_SHA256')
cat sums > copy
cat copy >> sums
reject duplicate 'expected one SHA-256 record'
echo "bad  $archive" > sums
reject invalid 'expected one SHA-256 record'
cp copy sums
echo changed >> fixture.tar.gz
reject mismatch 'checksum mismatch'
tar -czf fixture.tar.gz stackfork stackfork
sign_fixture
reject duplicate-entry 'expected one stackfork binary'
ln -s stackfork link
tar -czf fixture.tar.gz link
sign_fixture
reject absent 'expected one stackfork binary'
echo 'Installer checks passed.'
