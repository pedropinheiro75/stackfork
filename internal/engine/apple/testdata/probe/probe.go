// Package probe defines the fixed HTTP exchanges in the disposable VM.
package probe

import "fmt"

const (
	Normal byte = iota
	InterruptResponse
	InterruptUpload
	ClientClose
	RoundTrip
	UploadClose
	TwoProjects
)

const (
	Chunks = 32
	Size   = 66
	Length = Chunks * Size
)

// Chunk binds each position to this request. The service returns chunks
// in reverse order so a direct echo cannot pass the response check.
func Chunk(token string, n int) string {
	return fmt.Sprintf("%02d%s%s", n, token, token)
}

// PeerGeneration distinguishes the second project's launch history.
func PeerGeneration(generation uint64) uint64 { return generation + 7 }
