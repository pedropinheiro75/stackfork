package composeplan

import (
	_ "embed"

	"github.com/pedropinheiro75/stackfork/internal/compose"
)

//go:embed testdata/rendered.json
var sampleJSON []byte

//go:embed testdata/status/rendered.json
var statusSampleJSON []byte

// IsolateSample uses the saved rendering of the single trusted API.
// The caller must check the original Compose file against its pin first.
func IsolateSample(root, project string) (any, error) {
	return isolateSaved(sampleJSON, root, project)
}

// IsolateStatusSample does the same for the trusted build status program.
func IsolateStatusSample(root, project string) (any, error) {
	return isolateSaved(statusSampleJSON, root, project)
}

func isolateSaved(data []byte, root, project string) (any, error) {
	model, err := compose.DecodeJSON(data)
	if err != nil {
		return nil, err
	}
	return compose.Isolate(model, root, project, "")
}
