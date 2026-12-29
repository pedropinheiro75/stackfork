package guest

// ApplicationPin covers the exact manifest, including the descriptor of
// the fixed entry point, user and environment. Never interpret image commands.
const ApplicationPin = "sha256:0e223e6fb24d912a2805cf1a2837cb2d4e9ff9801095d3f1d24f147e1608ab5c"

// StatusPin covers the exact two-file build status image, separately from
// the API. Checking a prepared checkout needs only this reference.
const StatusPin = "sha256:e23ec8c8e18386daf07e93ab818134950c8473993d86ed5aefede56ed1a7d001"

// JobPin covers the exact one-file image of the one-shot job. The host
// approves this digest for a Docker client and the guest checks it again.
const JobPin = "sha256:4d2f7f9b5ed58031a1ec9dc28878583ad3cb5aec398a89bb74917d4bef77e2cf"
