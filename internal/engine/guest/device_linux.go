//go:build !arm64

package guest

import (
	"errors"
	"os"
)

func restrictDevices(*os.File, bool) error {
	return errors.New("guest device policy requires Linux arm64")
}
