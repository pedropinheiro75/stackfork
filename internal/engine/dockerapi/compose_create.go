package dockerapi

import (
	"encoding/json"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// composeHash is the client's hash of the only accepted service. It covers
// {"command":null,"entrypoint":null,"image":"hello-world","network_mode":"none"}
// and changes with any other service option.
const composeHash = "ef0d3c9029798e242a8db4309c5fc5303f9aea3641b6dd0ee912c72ee88e32c1"

const (
	composeService = "hello"
	composeFile    = "compose.yaml"

	numberLabel = "com.docker.compose.container-number"
	oneoffLabel = "com.docker.compose.oneoff"
)

// Compose 5.5.0 sends these exact bytes around the labels for a plain
// `docker compose up` of the accepted file. Unlike `docker run`, it sends no
// console size, so nothing in the body varies for one approved job.
const composeHead = `{"Hostname":"","Domainname":"","User":"","AttachStdin":false,"AttachStdout":true,` +
	`"AttachStderr":true,"Tty":false,"OpenStdin":false,"StdinOnce":false,"Env":null,"Cmd":null,` +
	`"Image":"` + HelloReference + `","Volumes":null,"WorkingDir":"","Entrypoint":null,"Labels":`

const composeTail = `,"HostConfig":{"Binds":null,"ContainerIDFile":"","LogConfig":{"Type":"","Config":null},` +
	`"NetworkMode":"none","PortBindings":{},"RestartPolicy":{"Name":"","MaximumRetryCount":0},` +
	`"AutoRemove":false,"VolumeDriver":"","VolumesFrom":null,"ConsoleSize":[0,0],"CapAdd":null,` +
	`"CapDrop":null,"CgroupnsMode":"","Dns":null,"DnsOptions":null,"DnsSearch":null,"ExtraHosts":[],` +
	`"GroupAdd":null,"IpcMode":"","Cgroup":"","Links":null,"OomScoreAdj":0,"PidMode":"",` +
	`"Privileged":false,"PublishAllPorts":false,"ReadonlyRootfs":false,"SecurityOpt":null,"UTSMode":"",` +
	`"UsernsMode":"","ShmSize":0,"Isolation":"","CpuShares":0,"Memory":0,"NanoCpus":0,` +
	`"CgroupParent":"","BlkioWeight":0,"BlkioWeightDevice":null,"BlkioDeviceReadBps":null,` +
	`"BlkioDeviceWriteBps":null,"BlkioDeviceReadIOps":null,"BlkioDeviceWriteIOps":null,"CpuPeriod":0,` +
	`"CpuQuota":0,"CpuRealtimePeriod":0,"CpuRealtimeRuntime":0,"CpusetCpus":"","CpusetMems":"",` +
	`"Devices":null,"DeviceCgroupRules":null,"DeviceRequests":null,"MemoryReservation":0,` +
	`"MemorySwap":0,"MemorySwappiness":null,"OomKillDisable":false,"PidsLimit":null,"Ulimits":null,` +
	`"CpuCount":0,"CpuPercent":0,"IOMaximumIOps":0,"IOMaximumBandwidth":0,"MaskedPaths":null,` +
	`"ReadonlyPaths":null}}`

// validDirectory checks the spelling only. The package has no access to the
// file system, so the owner must resolve symbolic links itself.
func validDirectory(dir string) bool {
	return len(dir) <= 1024 && path.IsAbs(dir) && path.Clean(dir) == dir &&
		utf8.ValidString(dir) && !strings.ContainsFunc(dir, unicode.IsControl)
}

// composeBody returns the only create body that the job accepts. The owner's
// values were checked before. JSON encodes them the way the client does.
func composeBody(project, dir, image string) string {
	labels, err := json.Marshal(map[string]string{
		hashLabel:                       composeHash,
		numberLabel:                     "1",
		"com.docker.compose.depends_on": "",
		"com.docker.compose.image":      image,
		oneoffLabel:                     "False",
		projectLabel:                    project,
		"com.docker.compose.project.config_files": path.Join(dir, composeFile),
		"com.docker.compose.project.working_dir":  dir,
		serviceLabel:                              composeService,
		"com.docker.compose.version":              "5.5.0",
	})
	if err != nil {
		panic(err) // A map of strings always encodes.
	}
	return composeHead + string(labels) + composeTail
}

func (c *ComposeJob) create(w http.ResponseWriter, r *http.Request) {
	// The server's write timeout can pass while the body is still on its way,
	// and would cut the refusal. Allow one limit for the body and one for the
	// reply.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * socketLimit)); err != nil {
		reject(w, http.StatusInternalServerError, "job setup failed")
		return
	}
	size := int64(len(c.body))
	if body, ok := readCreate(w, r, size, size); !ok {
		return
	} else if body != c.body || !only(r, "Content-Type", "application/json") || !only(r, "Upgrade") {
		rejectCreate(w)
		return
	}
	c.job.admit(w)
}
