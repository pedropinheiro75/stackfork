package dockerdisk

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Contents is what takes the space, by kind, as Docker counts it. The kinds do not add up to
// what Usage says: the logs of the containers, for example, are in none of them.
type Contents struct {
	Cache      Kind // of builds, without what an image has too
	Loose      Kind // images without a tag
	Images     Kind // the other ones
	Nameless   Kind // volumes that only Docker gave a name
	Volumes    Kind // the other ones
	Containers Kind // what they wrote outside of their volumes

	Volume map[string]Volume // each of them, by its name
	// ImageSize is what only that image has, by repository:tag. A layer that another image has
	// too stays when this one goes. It is less than 0 where Docker does not know it.
	ImageSize map[string]int64
}

// Kind is one of them. Used is how many a container has, Idle is how many Free takes away and
// Can is the size of those. Least says that Docker does not know the size of each one, so
// Size and Can are too small.
type Kind struct {
	Count, Used, Idle int
	Size, Can         int64
	Least             bool
}

// Volume is one volume. Project is the one of Compose: a label of it says so, or the container
// that has it.
type Volume struct {
	Project               string
	Size                  int64
	Known, Used, Nameless bool // Known says that Docker knows Size
}

// Can is all that Free takes away, and Least says that it is more than that.
func (c Contents) Can() int64  { return c.Cache.Can + c.Loose.Can + c.Nameless.Can }
func (c Contents) Least() bool { return c.Cache.Least || c.Loose.Least || c.Nameless.Least }

// Idle says that Free has something to take away.
func (c Contents) Idle() bool { return c.Cache.Idle+c.Loose.Idle+c.Nameless.Idle > 0 }

// SizeOf is what some volumes hold together. It is false when nobody counted one of them, or
// when Docker does not know its size.
func (c *Contents) SizeOf(volumes []string) (sum int64, known bool) {
	known = c != nil
	for i := 0; known && i < len(volumes); i++ {
		var v Volume
		v, known = c.Volume[volumes[i]]
		sum, known = sum+v.Size, known && v.Known
	}
	return sum, known
}

// Without is what is left after Free took something away. Of the volumes only the ones are
// gone that Docker named.
func (c Contents) Without(f Freed) Contents {
	switch f.Kind {
	case Cache:
		c.Cache = c.Cache.kept()
	case Images:
		c.Loose = c.Loose.kept()
	case Volumes:
		c.Volume = maps.Clone(c.Volume) // another page can read it now
		for _, name := range f.Names {
			delete(c.Volume, name)
		}
		c.sum()
	}
	return c
}

// kept is what is left of a kind when all that is idle went away.
func (k Kind) kept() Kind {
	return Kind{Count: k.Count - k.Idle, Used: k.Used, Size: k.Size - k.Can, Least: k.Least}
}

// sum counts the two kinds of volumes.
func (c *Contents) sum() {
	c.Nameless, c.Volumes = Kind{}, Kind{}
	for _, v := range c.Volume {
		k := &c.Volumes
		if v.Nameless {
			k = &c.Nameless
		}
		k.add(v.Size, v.Known, v.Used, v.Nameless)
	}
}

// Count asks Docker what takes the space. The engine goes through every volume for that,
// which takes many seconds on a machine with a lot of them. Only the summary has the size of
// all images (they share layers), and only the long form has each of them. The engine counts
// one time for two questions at once.
func Count(ctx context.Context) (Contents, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ask := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "docker", append([]string{"system", "df"}, args...)...)
		cmd.WaitDelay = time.Second // a child of it can keep the pipe open
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("docker system df: %w", err)
		}
		return string(out), nil
	}
	summary := make(chan string, 1)
	go func() {
		out, _ := ask("--format", "{{json .}}") //nolint:errcheck // the long form is enough without it
		summary <- out
	}()
	long, err := ask("-v", "--format", "{{json .}}")
	short := <-summary
	if err != nil { // an engine before 23 takes one question at a time
		if long, err = ask("-v", "--format", "{{json .}}"); err != nil {
			return Contents{}, err
		}
	}
	return parseContents(long, short)
}

func parseContents(long, summary string) (Contents, error) {
	var all struct {
		Images     []struct{ Repository, Tag, Containers, SharedSize, UniqueSize string }
		Containers []struct{ Size, Labels, Mounts string }
		Volumes    []struct{ Name, Labels, Links, Size string }
		BuildCache []struct{ CacheType, InUse, Shared, Size string }
	}
	if err := json.Unmarshal([]byte(long), &all); err != nil {
		return Contents{}, fmt.Errorf("docker system df: %w", err)
	}
	c := Contents{Volume: map[string]Volume{}, ImageSize: map[string]int64{}}
	for _, b := range all.BuildCache {
		if b.Shared == "true" {
			continue
		}
		size, known := ParseSize(b.Size)
		goes := b.CacheType != "internal" && b.CacheType != "frontend"            // `builder prune` keeps these
		c.Cache.add(size, known, b.InUse == "true", goes && (size > 0 || !known)) // many records are empty
	}
	var shared int64
	for _, i := range all.Images {
		own, known := ParseSize(i.UniqueSize)
		both, _ := ParseSize(i.SharedSize)
		shared = max(shared, both)
		if i.Repository == "<none>" && i.Tag == "<none>" {
			c.Loose.add(own, known, i.Containers != "0", true)
			continue
		}
		c.Images.add(own, known, i.Containers != "0", false)
		if !known {
			own = -1
		}
		c.ImageSize[i.Repository+":"+i.Tag] = own
	}
	c.Images.Size += shared
	for line := range strings.Lines(summary) {
		var row struct{ Type, Size string }
		if json.Unmarshal([]byte(line), &row) != nil || row.Type != "Images" {
			continue
		}
		if size, ok := ParseSize(row.Size); ok {
			c.Images.Size, c.Images.Least = max(size-c.Loose.Size, 0), false
		}
	}
	for _, v := range all.Volumes {
		one := Volume{Project: projectOf(v.Labels), Used: v.Links != "0"}
		one.Size, one.Known = ParseSize(v.Size)
		for _, l := range strings.Split(v.Labels, ",") {
			if key, _, _ := strings.Cut(l, "="); key == anonymousLabel {
				one.Nameless = anonymous.MatchString(v.Name)
			}
		}
		c.Volume[v.Name] = one
	}
	c.sum()
	for _, x := range all.Containers {
		own, _, _ := strings.Cut(x.Size, " ") // "12kB (virtual 1.2GB)"
		size, known := ParseSize(own)
		c.Containers.add(size, known, false, false)
		if p := projectOf(x.Labels); p != "" { // a volume without a name is of its container
			for _, name := range strings.Split(x.Mounts, ",") {
				if v := c.Volume[name]; v.Nameless {
					v.Project = p
					c.Volume[name] = v
				}
			}
		}
	}
	return c, nil
}

// projectOf is the Compose project of a container or of a volume.
func projectOf(labels string) string {
	for _, l := range strings.Split(labels, ",") {
		if p, ok := strings.CutPrefix(l, "com.docker.compose.project="); ok {
			return p
		}
	}
	return ""
}

// add counts one more. goes says that Free takes it away when nothing uses it.
func (k *Kind) add(size int64, known, used, goes bool) {
	k.Count++
	k.Size += size
	k.Least = k.Least || !known
	if used {
		k.Used++
	} else if goes {
		k.Idle++
		k.Can += size
	}
}

var (
	sizeText = regexp.MustCompile(`^([0-9.]+)\s*([A-Za-z]*)$`)
	units    = map[string]float64{"": 1, "b": 1, "kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12,
		"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40}
)

// ParseSize reads the sizes that Docker writes: "190MB", "11.16kB", "1.2GiB".
func ParseSize(s string) (int64, bool) {
	m := sizeText.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[1], 64)
	unit, ok := units[strings.ToLower(m[2])]
	if err != nil || !ok {
		return 0, false
	}
	return int64(f * unit), true
}
