package composeplan

import (
	_ "embed"

	"github.com/pedropinheiro75/stackfork/internal/compose"
)

//go:embed testdata/rendered.json
var sampleJSON []byte

// IsolateSample uses the saved rendering of the single trusted API.
// The caller must check the original Compose file against its pin first.
func IsolateSample(root, project string) (any, error) {
	model, err := compose.DecodeJSON(sampleJSON)
	if err != nil {
		return nil, err
	}
	return compose.Isolate(model, root, project, "")
}
