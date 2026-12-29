package guest

import (
	"fmt"
	"os"
)

// entered reports whether the child has ended, and fails if it ended as another
// program. Call it before each wait, because the wait drops the evidence.
//
// An unchanged program can't report its own start. The readiness pipe closes in
// its exec, but also when the bootstrap ends without one. The output and the
// exit status of a failed bootstrap can look like those of a short program. The
// kernel's name for the process can't: the bootstrap runs as init and never
// renames itself. An exec that fails after the new name is set ends in a signal,
// which never counts as a result.
func (c *Child) entered(program string) (ended bool, err error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", c.PID))
	if err != nil {
		return false, err
	}
	name, ended := endedProcess(string(stat))
	if ended && name != program {
		return true, errJobStart
	}
	return ended, nil
}
