//go:build !arm64

package guest

import (
	"errors"
	"os"
)

func denyDevices(*os.File) error {
	return errors.New("guest device policy requires Linux arm64")
}
