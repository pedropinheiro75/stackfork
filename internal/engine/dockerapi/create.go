package dockerapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var imagePattern = regexp.MustCompile(`^[a-z0-9]+([.-][a-z0-9]+)*(:[0-9]{1,5})?(/[a-z0-9]+([._-][a-z0-9]+)*)+@sha256:[a-f0-9]{64}$`)

// Docker CLI 29.8.2 sends these exact bytes around the image reference and
// the console size for `docker run --rm <image>`. A byte comparison refuses
// every override, duplicate and unknown field.
const createHead = `{"Hostname":"","Domainname":"","User":"","AttachStdin":false,"AttachStdout":true,` +
	`"AttachStderr":true,"Tty":false,"OpenStdin":false,"StdinOnce":false,"Env":null,"Cmd":null,` +
	`"Image":"`

const createMiddle = `","Volumes":{},"WorkingDir":"","Entrypoint":null,"Labels":{},"HostConfig":{"Binds":null,` +
	`"ContainerIDFile":"","LogConfig":{"Type":"","Config":{}},"NetworkMode":"default",` +
	`"PortBindings":{},"RestartPolicy":{"Name":"no","MaximumRetryCount":0},"AutoRemove":true,` +
	`"VolumeDriver":"","VolumesFrom":null,"ConsoleSize":[`

const createTail = `],"CapAdd":null,"CapDrop":null,` +
	`"CgroupnsMode":"","Dns":null,"DnsOptions":[],"DnsSearch":[],"ExtraHosts":null,"GroupAdd":null,` +
	`"IpcMode":"","Cgroup":"","Links":null,"OomScoreAdj":0,"PidMode":"","Privileged":false,` +
	`"PublishAllPorts":false,"ReadonlyRootfs":false,"SecurityOpt":null,"UTSMode":"","UsernsMode":"",` +
	`"ShmSize":0,"Isolation":"","CpuShares":0,"Memory":0,"NanoCpus":0,"CgroupParent":"",` +
	`"BlkioWeight":0,"BlkioWeightDevice":[],"BlkioDeviceReadBps":[],"BlkioDeviceWriteBps":[],` +
	`"BlkioDeviceReadIOps":[],"BlkioDeviceWriteIOps":[],"CpuPeriod":0,"CpuQuota":0,` +
	`"CpuRealtimePeriod":0,"CpuRealtimeRuntime":0,"CpusetCpus":"","CpusetMems":"","Devices":[],` +
	`"DeviceCgroupRules":null,"DeviceRequests":null,"MemoryReservation":0,"MemorySwap":0,` +
	`"MemorySwappiness":-1,"OomKillDisable":false,"PidsLimit":0,"Ulimits":null,"CpuCount":0,` +
	`"CpuPercent":0,"IOMaximumIOps":0,"IOMaximumBandwidth":0,"MaskedPaths":null,` +
	`"ReadonlyPaths":null},"NetworkingConfig":{"EndpointsConfig":{"default":{"IPAMConfig":null,` +
	`"Links":null,"Aliases":null,"DriverOpts":null,"GwPriority":0,"NetworkID":"","EndpointID":"",` +
	`"Gateway":"","IPAddress":"","MacAddress":"","IPPrefixLen":0,"IPv6Gateway":"",` +
	`"GlobalIPv6Address":"","GlobalIPv6PrefixLen":0,"DNSNames":null}}}}`

// The shortest and longest console sizes, as rows and columns.
const (
	minConsole = int64(len("0,0"))
	maxConsole = int64(len("65535,65535"))
)

// createProfile returns the accepted body up to the console size.
func createProfile(image string) string {
	return createHead + image + createMiddle
}

// accepts compares the body with the profile. Only the console size can
// vary: [0,0] for redirected output, or the size of the client's terminal.
// The size is checked and then dropped.
func (j *Job) accepts(body string) bool {
	size, head := strings.CutPrefix(body, j.profile)
	size, tail := strings.CutSuffix(size, createTail)
	if !head || !tail {
		return false
	}
	first, second, _ := strings.Cut(size, ",")
	rows, _ := strconv.ParseUint(first, 10, 16)
	columns, _ := strconv.ParseUint(second, 10, 16)
	// Formatting the numbers again exposes parse errors, values out of
	// range and other spellings, such as a leading zero.
	return (rows == 0) == (columns == 0) && size == fmt.Sprintf("%d,%d", rows, columns)
}

func (j *Job) create(w http.ResponseWriter, r *http.Request) {
	fixed := int64(len(j.profile) + len(createTail))
	body, ok := readCreate(w, r, fixed+minConsole, fixed+maxConsole)
	if !ok {
		return
	}
	if !j.accepts(body) {
		rejectCreate(w)
		return
	}
	j.admit(w)
}

// readCreate returns a complete body within the size limits, or answers the
// request itself. It reads nothing from a request that has the wrong framing.
func readCreate(w http.ResponseWriter, r *http.Request, shortest, longest int64) (string, bool) {
	// The server's write timeout can pass while the body is still on its way,
	// and would cut the refusal. Allow one limit for the body and one for the
	// reply.
	c, now := http.NewResponseController(w), time.Now()
	if c.SetReadDeadline(now.Add(socketLimit)) != nil || c.SetWriteDeadline(now.Add(2*socketLimit)) != nil {
		reject(w, http.StatusInternalServerError, "job setup failed")
		return "", false
	}
	if r.ContentLength < shortest || r.ContentLength > longest || len(r.TransferEncoding) != 0 ||
		r.Header.Get("Upgrade") != "" || r.Header.Get("Content-Type") != "application/json" {
		rejectCreate(w)
		return "", false
	}
	body := make([]byte, r.ContentLength)
	if _, err := io.ReadFull(r.Body, body); err != nil {
		rejectCreate(w)
		return "", false
	}
	return string(body), true
}

// Don't answer 404 for another image. The client would try to pull it.
func rejectCreate(w http.ResponseWriter) {
	reject(w, http.StatusBadRequest, "unsupported container options or image")
}

// admit consumes the job for a checked create request.
func (j *Job) admit(w http.ResponseWriter) {
	if !j.claim(jobIdle) {
		conflict(w)
		return
	}
	defer j.work.Done()
	time.AfterFunc(setupLimit, j.expire)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(struct {
		ID       string `json:"Id"`
		Warnings []string
	}{j.id, []string{}})
	// A client without the ID can't continue. The job stays consumed.
	if err := flush(w); err != nil {
		j.cancel(err)
	}
}
