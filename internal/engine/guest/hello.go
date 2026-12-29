package guest

import "strings"

// The official linux/arm64 hello-world image and the program in its only
// layer. The manifest digest covers the config, the layer and the command
// /hello. Nobody can choose another image at run time.
//
// These are variables only because a VM test must link a guest and a helper
// with the digests of its own small program: this repository doesn't have the
// official image. scripts/build-guest-trial.sh links neither with other values,
// and its helper accepts only the guest from the same build.
var (
	helloPin    = "sha256:5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e"
	helloConfig = "eb84fdc6f2a3a064445bb2a2fbc89c515666c428d6c96b6ab68a4cd218819688"
	helloLayer  = "58dee6a49ef1c01bb8a00180d70f55b3527c8e7326a05b3c5135c4ff60cfb6d6"
	helloSHA256 = "aadcf773dad62f26c8fc7f2e4a0298aaca63ec90ec0e2e467191479baa20baec"
)

// helloProgram is the file name of the program and its mode in the guest.
const helloProgram = "hello"

// HelloPin returns the digest of the approved manifest.
func HelloPin() string { return helloPin }

// HelloBlobs returns the names of the three files of the image. Each name is
// the SHA-256 of the file. The first one is the manifest.
func HelloBlobs() [3]string {
	return [3]string{strings.TrimPrefix(helloPin, "sha256:"), helloConfig, helloLayer}
}

// endedProcess reads /proc/PID/stat of a child that nobody has waited for. The
// kernel sets the name in execve, once the old program can no longer return. It
// keeps the name until the wait, however short the new program ran.
func endedProcess(stat string) (name string, ended bool) {
	// The name can have spaces and parentheses. Only numbers follow it.
	open, end := strings.IndexByte(stat, '('), strings.LastIndex(stat, ") ")
	if open < 0 || end <= open {
		return "", false
	}
	return stat[open+1 : end], strings.HasPrefix(stat[end+2:], "Z ")
}
