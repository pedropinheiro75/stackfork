// Package dockerdisk measures the disk that holds Docker's data (the VM's
// disk on macOS) and frees the space nothing can miss: build cache,
// dangling images and anonymous volumes no container uses. Named volumes,
// where databases live, are never touched.
package dockerdisk

import (
	"cmp"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// WarnPercent is the usage at which doctor and the dashboard warn.
const WarnPercent = 85

// Usage is the Docker data filesystem as `df` sees it from a container.
type Usage struct {
	SizeKB, AvailKB int64
	Percent         int
}

func (u Usage) Full() bool { return u.Percent >= WarnPercent }

// String reads like "74% used, 15.2 GB free of 63.6 GB".
func (u Usage) String() string {
	return fmt.Sprintf("%d%% used, %s free of %s", u.Percent, gb(u.AvailKB), gb(u.SizeKB))
}

func gb(kb int64) string { return fmt.Sprintf("%.1f GB", float64(kb)*1024/1e9) }

// Measure runs `df` on the root of a throwaway container: its overlay root
// reports the filesystem under /var/lib/docker.
// ponytail: one short container per call; callers cache the result.
func Measure(ctx context.Context) (Usage, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "none",
		"alpine:3.20", "df", "-Pk", "/").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "no space left") {
			return Usage{Percent: 100}, nil
		}
		return Usage{}, fmt.Errorf("docker run df: %s", msg)
	}
	return parseDF(string(out))
}

func parseDF(out string) (Usage, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(f) < 5 {
		return Usage{}, fmt.Errorf("unexpected df output: %q", out)
	}
	size, err1 := strconv.ParseInt(f[1], 10, 64)
	avail, err2 := strconv.ParseInt(f[3], 10, 64)
	pct, err3 := strconv.Atoi(strings.TrimSuffix(f[4], "%"))
	if err1 != nil || err2 != nil || err3 != nil {
		return Usage{}, fmt.Errorf("unexpected df output: %q", out)
	}
	return Usage{SizeKB: size, AvailKB: avail, Percent: pct}, nil
}

// anonymous matches the 64-hex names Docker gives anonymous volumes, and anonymousLabel is
// the mark that it puts on them since version 23.
var anonymous = regexp.MustCompile(`^[0-9a-f]{64}$`)

const anonymousLabel = "com.docker.volume.anonymous"

// AnonymousVolumes keeps the dangling volumes with anonymous names, so a
// named volume (a database) is never in the list, whatever the Docker
// version's `volume prune` default is.
func AnonymousVolumes(dangling []string) []string {
	var out []string
	for _, v := range dangling {
		if anonymous.MatchString(v) {
			out = append(out, v)
		}
	}
	return out
}

// The kinds that Free takes away.
const (
	Cache   = "cache"
	Images  = "images"
	Volumes = "volumes"
)

// Freed is one kind that is gone. Size is what Docker says, which is nothing for volumes: it
// has their names. Text is the line for a terminal.
type Freed struct {
	Kind, Text string
	Size       int64
	Names      []string
}

// run gives what docker wrote, also when it failed after a part of the work.
func run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, said strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &said
	err := cmd.Run()
	if err != nil {
		err = fmt.Errorf("docker %s: %s", strings.Join(args[:2], " "), cmp.Or(strings.TrimSpace(said.String()), err.Error()))
	}
	return out.String(), err
}

// Unused are the volumes that Free takes away: no container has them, and both their name and
// their label are from Docker. A person can give a volume such a name too.
func Unused(ctx context.Context) ([]string, error) {
	out, err := run(ctx, "volume", "ls", "-q", "--filter", "dangling=true", "--filter", "label="+anonymousLabel)
	if err != nil {
		return nil, err
	}
	return AnonymousVolumes(strings.Fields(out)), nil
}

// Free removes the build cache, dangling images and unused anonymous volumes: the ones of
// kinds, or all three. Of the volumes only the ones go that a person agreed to lose, by their
// names. nil is a person who agreed to all of them.
func Free(ctx context.Context, agreed []string, kinds ...string) ([]Freed, error) {
	var report []Freed
	wants := func(kind string) bool { return len(kinds) == 0 || slices.Contains(kinds, kind) }
	for _, p := range []struct {
		kind, name string
		args       []string
	}{{Cache, "build cache", []string{"builder", "prune", "-f"}}, {Images, "dangling images", []string{"image", "prune", "-f"}}} {
		if !wants(p.kind) {
			continue
		}
		out, err := run(ctx, p.args...)
		if err != nil {
			return report, err
		}
		said, n := total(out)
		report = append(report, Freed{Kind: p.kind, Text: p.name + ": " + said, Size: n})
	}
	if !wants(Volumes) {
		return report, nil
	}
	unused, err := Unused(ctx)
	if err != nil {
		return report, err
	}
	if agreed != nil {
		unused = slices.DeleteFunc(unused, func(v string) bool { return !slices.Contains(agreed, v) })
	}
	var gone []string
	for vols := range slices.Chunk(unused, 100) { // a command line has an end
		out, rmErr := run(ctx, append([]string{"volume", "rm"}, vols...)...)
		gone = append(gone, AnonymousVolumes(strings.Fields(out))...)
		if rmErr != nil && err == nil { // one that a container has again: the others go
			err = rmErr
		}
	}
	return append(report, Freed{Kind: Volumes, Text: fmt.Sprintf("anonymous volumes no container uses: %d removed (named volumes kept)", len(gone)), Names: gone}), err
}

// total is the line of a prune that says how much is free now: "Total:  9.6GB".
func total(out string) (string, int64) {
	for line := range strings.Lines(out) {
		if line = strings.TrimSpace(line); strings.HasPrefix(strings.ToLower(line), "total") {
			_, size, _ := strings.Cut(line, ":")
			n, _ := ParseSize(size)
			return line, n
		}
	}
	return "nothing to reclaim", 0
}
