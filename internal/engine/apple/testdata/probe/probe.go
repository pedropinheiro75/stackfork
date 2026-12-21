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
	StopProject
	SleepSeries
	StopSeries
	SharedWake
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
func PeerGeneration(mode byte, generation uint64) uint64 {
	if Retires(mode) {
		// The peer starts explicitly from Stopped. The primary already
		// advanced once before it went to sleep.
		return generation - 1
	}
	return generation + 7
}

func Shared(mode byte) bool { return mode == TwoProjects || Retires(mode) }

func Series(mode byte) bool { return mode == SleepSeries || mode == StopSeries }

func Retires(mode byte) bool { return mode == StopProject || Series(mode) || mode == SharedWake }

func UsesAPI(mode byte) bool {
	return mode == Normal || mode == TwoProjects || Series(mode) || mode == SharedWake
}

// PeerReads covers before, during and after sleep, then wake and stop.
const PeerReads = 5
