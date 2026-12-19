// Package composeplan describes a small subset of an already isolated
// Compose model. Planning grants no permission to fetch or run an image.
package composeplan

import (
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/identity"
)

type Plan struct {
	Project  string
	Services []Service
}

// Service has a read-only root and a single TCP target. Publication
// requires a fresh loopback port. No host port comes from the model.
type Service struct {
	Name, Image string
	Target      uint16
	Budget      guest.Budget
}

var (
	ErrIdentity    = errors.New("isolated project or root label does not match")
	ErrUnsupported = errors.New("unsupported Compose model")
	ErrBudget      = errors.New("missing or invalid resource limits")
	ErrCapacity    = errors.New("project exceeds available guest capacity")
)

type object = map[string]any

var (
	serviceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	pinned      = regexp.MustCompile(`^[a-z0-9]+([.-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)+@sha256:[0-9a-f]{64}$`)
	cpu         = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})(\.[0-9]{1,3})?$`)
)

// FromIsolated expects the result of compose.Isolate on a rendered model.
// The checkout and branch come from the caller's trusted instance.
// Reject the entire project before any allocation or launch.
func FromIsolated(model any, root, branch string, available guest.Budget) (Plan, error) {
	if root == "" || branch == "" {
		return Plan{}, ErrIdentity
	}
	resolved, err := identity.ResolvePath(root)
	if err != nil {
		return Plan{}, ErrIdentity
	}
	project, err := identity.ProjectName(resolved, branch)
	m, ok := model.(object)
	if err != nil || !ok || m["name"] != project {
		return Plan{}, ErrIdentity
	}
	services, ok := m["services"].(object)
	if len(m) != 3 || !ok || len(services) == 0 || len(services) > 16 ||
		!reflect.DeepEqual(m["networks"], object{"default": object{"name": project + "_default"}}) {
		return Plan{}, ErrUnsupported
	}
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)
	result := Plan{Project: project}
	label := strings.ReplaceAll(resolved, "$", "$$")
	for _, name := range names {
		s, err := parseService(name, services[name], label)
		if err != nil {
			return Plan{}, err
		}
		b := s.Budget
		if b.CPU > available.CPU || b.Memory > available.Memory || b.Tasks > available.Tasks {
			return Plan{}, ErrCapacity
		}
		available.CPU -= b.CPU
		available.Memory -= b.Memory
		available.Tasks -= b.Tasks
		result.Services = append(result.Services, s)
	}
	return result, nil
}

func parseService(name string, raw any, label string) (Service, error) {
	m, ok := raw.(object)
	if !ok || !serviceName.MatchString(name) {
		return Service{}, ErrUnsupported
	}
	if !reflect.DeepEqual(m["labels"], object{identity.LabelRoot: label}) {
		return Service{}, ErrIdentity
	}
	image, _ := m["image"].(string)
	ports, _ := m["ports"].([]any)
	if len(m) != 8 || m["read_only"] != true || len(image) > 255 || !pinned.MatchString(image) ||
		!reflect.DeepEqual(m["networks"], object{"default": nil}) || len(ports) != 1 {
		return Service{}, ErrUnsupported
	}
	p, _ := ports[0].(object)
	target := number(p["target"], 16)
	if len(p) != 4 || p["host_ip"] != "127.0.0.1" || p["mode"] != "ingress" || p["protocol"] != "tcp" || target == 0 {
		return Service{}, ErrUnsupported
	}
	b, ok := limits(m)
	if !ok {
		return Service{}, ErrBudget
	}
	return Service{Name: name, Image: image, Target: uint16(target), Budget: b}, nil
}

func number(raw any, bits int) uint64 {
	n, _ := raw.(json.Number)
	return positive(string(n), bits)
}

func positive(s string, bits int) uint64 {
	if len(s) == 0 || s[0] < '1' || s[0] > '9' {
		return 0
	}
	n, err := strconv.ParseUint(s, 10, bits)
	if err != nil {
		return 0
	}
	return n
}

// Keep CPU fractions exact. This profile accepts whole MiB and up to
// three decimal places for CPU, matching the guest's millicores.
func limits(m object) (guest.Budget, bool) {
	cores, _ := m["cpus"].(json.Number)
	memory, _ := m["mem_limit"].(string)
	mib, ok := strings.CutSuffix(memory, "m")
	if !ok || !cpu.MatchString(string(cores)) {
		return guest.Budget{}, false
	}
	whole, part, _ := strings.Cut(string(cores), ".")
	fraction, _ := strconv.ParseUint((part + "000")[:3], 10, 16)
	b := guest.Budget{CPU: positive(whole, 32)*1000 + fraction, Memory: positive(mib, 32) << 20, Tasks: number(m["pids_limit"], 31)}
	return b, b.CPU >= 10 && b.Memory > 0 && b.Tasks > 0
}
