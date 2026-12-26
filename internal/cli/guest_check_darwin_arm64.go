package cli

import (
	"errors"
	"fmt"
	"io"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple"
)

func checkGuestAPI(stdout io.Writer, root, base string) (int, error) {
	port, err := apple.CheckPrepared(root, base)
	if err != nil {
		return 1, errors.New("checkout does not match the prepared guest API trial")
	}
	fmt.Fprintf(stdout, "Prepared guest API at 127.0.0.1:%d. Startup was not checked.\n", port)
	return 0, nil
}
