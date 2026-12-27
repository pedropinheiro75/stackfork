package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dockerdisk"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/prune"
)

// Disk says how full the disk of Docker is, what takes the space and what can go. The server
// writes it in parts (GET /fragments/disk), as the other views, from what it knows: a poll
// waits for nothing. Both questions to Docker take a while, so they run in the background. A
// measure starts a container for a second, and a count goes through every volume.

// diskTTL is how old a measure and a count can be. While the disk is almost full, somebody
// frees space, here or in a terminal: the measure is soon a new one. The notice over every
// view only needs to know about how much can go, and a count is a lot of work for Docker.
const (
	diskTTL     = 5 * time.Minute
	fullDiskTTL = 30 * time.Second
	noticeTTL   = time.Hour
)

type diskState struct {
	mu             sync.Mutex
	usage          *dockerdisk.Usage    // nil before the first measure
	contents       *dockerdisk.Contents // nil before the first count
	read, from     time.Time            // when each of them is from
	measure, count look
	asked          bool // a person waits for them
	frees          int  // how often something went away: an answer to a question from before that is of no use
}

// look is one of the two questions to Docker.
type look struct {
	at     time.Time     // when the last one ended
	end    chan struct{} // of the one on its way, nil without one
	silent bool          // Docker had no answer to the last one
}

func (d *diskState) ttl() time.Duration {
	if d.usage != nil && d.usage.Full() {
		return fullDiskTTL
	}
	return diskTTL
}

// lookAtDisk starts a measure when the last one is too old, and a count when that is older
// than counted (0 for no count). While every environment sleeps it starts nothing, so that
// Docker can rest. again is a person who asks: then it does both.
func (s *Server) lookAtDisk(counted time.Duration, again bool) {
	d := &s.disk
	d.mu.Lock()
	defer d.mu.Unlock()
	measure := d.measure.end == nil && (again || time.Since(d.measure.at) > d.ttl())
	count := d.count.end == nil && (again || counted > 0 && time.Since(d.count.at) > counted)
	d.asked = d.asked || again
	if !measure && !count || !again && inventory.AllSleeping(s.inventoryOptions()) {
		return
	}
	if measure {
		s.look(&d.measure, func(ctx context.Context, from time.Time) (func(), error) {
			u, err := dockerdisk.Measure(ctx)
			return func() { d.usage, d.read = &u, from }, err
		})
	}
	if count {
		s.look(&d.count, func(ctx context.Context, from time.Time) (func(), error) {
			c, err := dockerdisk.Count(ctx)
			return func() { d.contents, d.from = &c, from }, err
		})
	}
}

// look asks Docker one of them in the background. The caller has the lock, and so has the
// function that keeps the answer. When something went away meanwhile it asks once more, but
// not when every environment went to sleep, nor after the end of the dashboard.
func (s *Server) look(l *look, ask func(context.Context, time.Time) (keep func(), err error)) {
	d := &s.disk
	end := make(chan struct{})
	l.end = end
	go func() {
		defer close(end)
		for {
			d.mu.Lock()
			frees := d.frees
			d.mu.Unlock()
			keep, err := ask(s.ctx, time.Now())
			d.mu.Lock()
			useful, over := frees == d.frees, s.ctx.Err() != nil
			if !useful && !over && (d.asked || !inventory.AllSleeping(s.inventoryOptions())) {
				d.mu.Unlock()
				continue
			}
			if useful && !over {
				l.at, l.silent = time.Now(), err != nil
				if err == nil {
					keep()
				}
			}
			l.end = nil
			d.asked = d.asked && (d.measure.end != nil || d.count.end != nil)
			d.mu.Unlock()
			return
		}
	}()
}

// measured waits for the measure on its way.
func (d *diskState) measured() {
	d.mu.Lock()
	end := d.measure.end
	d.mu.Unlock()
	if end != nil {
		<-end
	}
}

// old says that something is gone: the next look asks Docker again.
func (d *diskState) old() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.frees++
	d.measure.at, d.count.at = time.Time{}, time.Time{}
}

// known is what the last measure and the last count said, for one page. The older one of them
// says how old the page is. A look in the background shows only when nothing is known yet.
func (d *diskState) known() diskView {
	d.mu.Lock()
	defer d.mu.Unlock()
	v := diskView{Read: d.read, Late: d.measure.silent || d.count.silent && d.contents != nil, silent: d.count.silent, contents: d.contents,
		Looking: d.asked || d.measure.end != nil && d.usage == nil || d.count.end != nil && d.contents == nil}
	if d.contents != nil && d.from.Before(d.read) {
		v.Read = d.from
	}
	if d.usage != nil {
		v.usage = *d.usage
	}
	return v
}

// handleDisk is GET /api/disk: {} before the first measure. An open page asks every minute, and
// that starts the next one. Its polls show what it said (disk-banner, count-disk). When the
// disk is almost full, the banner says how much can go.
func (s *Server) handleDisk(w http.ResponseWriter, r *http.Request) {
	u, counted := s.disk.known().usage, time.Duration(0)
	if u.Full() {
		counted = noticeTTL
	}
	s.lookAtDisk(counted, false)
	body := map[string]any{}
	if u.Percent > 0 {
		body = map[string]any{"percent": u.Percent, "text": "Docker disk: " + u.String(), "full": u.Full()}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// freeSpace does what `stackfork doctor --free-space` does, or only one kind of it, and
// measures again. agreed are the volumes that the question named (askFree). No volume with a
// name goes, so no database of a branch does.
func (s *Server) freeSpace(kind string, agreed *[]string) actionResponse {
	var kinds []string
	switch kind {
	case "":
	case dockerdisk.Cache, dockerdisk.Images, dockerdisk.Volumes:
		kinds = []string{kind}
	default:
		return actionResponse{Message: "unknown kind of space"}
	}
	volumes := []string{} // nobody was asked
	if agreed != nil {
		volumes = append(volumes, *agreed...)
	}
	freed, err := dockerdisk.Free(context.Background(), volumes, kinds...)
	msg := freedText(freed, s.disk.took(freed))
	s.lookAtDisk(diskTTL, true) // Docker is awake after that, also when every environment sleeps
	s.disk.measured()           // the page shows it with the answer
	if err != nil {
		return actionResponse{Message: strings.TrimPrefix(msg+". "+err.Error(), nothingFreed+". ")}
	}
	return actionResponse{OK: true, Message: msg}
}

// took takes what is gone out of the last count, so that the page shows it before the next
// one, and gives the size that the volumes had: Docker does not say it. It is less than 0
// when nobody knows. The rest of the count stays as old as it is.
func (d *diskState) took(freed []dockerdisk.Freed) (volumes int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.frees++
	for _, f := range freed {
		if f.Kind == dockerdisk.Volumes {
			var known bool
			if volumes, known = d.contents.SizeOf(f.Names); !known {
				volumes = -1
			}
		}
		if d.contents != nil {
			left := d.contents.Without(f)
			d.contents = &left
		}
	}
	return volumes
}

const nothingFreed = "There was nothing to free"

// freedText is what a person reads after that.
func freedText(freed []dockerdisk.Freed, volumes int64) string {
	var parts []string
	var sum int64
	least := false
	for _, f := range freed {
		size, what := f.Size, "build cache"
		switch f.Kind {
		case dockerdisk.Images:
			what = "images without a tag"
		case dockerdisk.Volumes:
			size, what = volumes, "volumes without a name"
			if n := len(f.Names); n > 0 && size <= 0 {
				parts, least = append(parts, plural(n, "volume")+" without a name"), size < 0
			}
		}
		if size > 0 {
			parts, sum = append(parts, spaceText(size)+" of "+what), sum+size
		}
	}
	switch len(parts) {
	case 0:
		return nothingFreed
	case 1:
		return "Freed " + parts[0]
	}
	return "Freed " + amount(sum, least) + ": " + strings.Join(parts, ", ")
}

// diskView is the view, and what the shell says of it.
type diskView struct {
	Read    time.Time // of the measure
	Late    bool      // Docker had no answer since then
	Looking bool      // somebody waits for Docker to measure or to count
	Asleep  bool      // nobody asks Docker while every environment sleeps
	Away    bool      // Docker does not answer: nothing can go now
	Scopes  []diskScope

	usage    dockerdisk.Usage
	contents *dockerdisk.Contents
	silent   bool
}

func (s *Server) handleDiskFragment(w http.ResponseWriter, r *http.Request) {
	inv, err := s.collect()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.lookAtDisk(diskTTL, false)
	v := s.disk.known()
	v.Asleep = v.contents == nil && !v.Looking && inventory.AllSleeping(s.inventoryOptions())
	if v.Away = inv.Docker.Silent(); !v.Away {
		v.Scopes = s.diskScopes(inv, v.contents)
	}
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "disk-parts", v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes()) //nolint:errcheck // client gone
}

// Percent is 0 before the first measure.
func (v diskView) Percent() int { return v.usage.Percent }
func (v diskView) Full() bool   { return v.usage.Full() }

// Tone is the colour of a disk that is almost full.
func (v diskView) Tone() string {
	switch {
	case v.usage.Percent >= 95:
		return "failed"
	case v.usage.Full():
		return "attention"
	}
	return ""
}

func (v diskView) size() int64 { return v.usage.SizeKB << 10 }
func (v diskView) used() int64 { return max(v.usage.SizeKB-v.usage.AvailKB, 0) << 10 }
func (v diskView) can() int64 {
	if v.contents == nil {
		return 0
	}
	return v.contents.Can()
}

// Used is "18 of 34 GB used by Docker", "" before the first measure. A disk without any place
// left cannot start the container that measures it, so its size is not known.
func (v diskView) Used() string {
	if v.usage.SizeKB == 0 {
		if v.Full() {
			return "Docker has no space left"
		}
		return ""
	}
	round := func(n int64) string { // whole GB: this is about the disk
		if n >= 10e9 {
			return fmt.Sprintf("%.0f GB", float64(n)/1e9)
		}
		return spaceText(n)
	}
	used, size := round(v.used()), round(v.size())
	if one, unit, _ := strings.Cut(used, " "); strings.HasSuffix(size, " "+unit) {
		used = one
	}
	return used + " of " + size + " used by Docker"
}

// CanFree says that Free has something to do, or that nobody knows it yet. Free is how much,
// "" when nobody knows all of it.
func (v diskView) CanFree() bool { return !v.Away && (v.contents == nil || v.contents.Idle()) }
func (v diskView) Free() string {
	if v.can() == 0 || v.contents.Least() {
		return ""
	}
	return spaceText(v.can())
}

// diskPart is one part of the bar. Tight has no place for its size: tiny in no window, small in
// one with less than 860 px for the page.
type diskPart struct {
	Class, Says, Size, Tight string
	Share                    float64 // of the disk, in percent
}

func (v diskView) Bar() []diskPart {
	if v.usage.SizeKB == 0 {
		return nil
	}
	can := min(v.can(), v.used())
	part := func(class, says string, n int64) diskPart {
		p := diskPart{Class: class, Says: says, Size: spaceText(n), Share: math.Round(float64(n)/float64(v.size())*1000) / 10}
		if p.Share < 7 {
			p.Tight = " disk-tiny"
		} else if p.Share < 15 {
			p.Tight = " disk-small"
		}
		return p
	}
	free := part("free", "Free", v.usage.AvailKB<<10)
	if v.contents == nil {
		return []diskPart{part("stays", "Used", v.used()), free}
	}
	parts := []diskPart{part("stays", "Stays: images, volumes, containers", v.used()-can), free}
	if can > 0 {
		parts = append([]diskPart{part("can", "Can be freed now", can)}, parts...)
	}
	return parts
}

// diskKind is one kind of what takes the space. Can is the part that can go, in words, Goes
// says that there is one and Free is how much that is, "" when nobody knows. Asks says that it
// does not come back.
type diskKind struct {
	ID, Icon, Name, Note, Size, Can, Free string
	Goes, Asks                            bool
}

// Kinds always has the same rows, first the ones that can go. While Docker counts they have
// no size. One more row has what no kind has, when that is worth a look.
func (v diskView) Kinds() []diskKind {
	c := dockerdisk.Contents{}
	if v.contents != nil {
		c = *v.contents
	}
	known := func(k dockerdisk.Kind) string { // how much can go
		if k.Can == 0 && k.Least {
			return ""
		}
		return amount(k.Can, k.Least)
	}
	// left is what nobody uses any more: k.Used of them are in use
	left := func(id, icon, name, note string, k dockerdisk.Kind) diskKind {
		row := diskKind{ID: id, Icon: icon, Name: name, Note: note, Size: amount(k.Size, k.Least), Can: "Nothing to free", Goes: k.Idle > 0}
		if k.Count > 0 && k.Idle == 0 {
			row.Can = "Containers use them"
		}
		if !row.Goes {
			return row
		}
		if row.Can = "It can go"; k.Idle > 1 {
			row.Can = fmt.Sprintf("All %d can go", k.Idle)
		}
		row.Free = known(k)
		if k.Used > 0 {
			row.Can = fmt.Sprintf("%d of %d can go", k.Idle, k.Count)
			if row.Free != "" {
				row.Can += ", " + row.Free
			}
		}
		return row
	}
	cache := diskKind{ID: dockerdisk.Cache, Icon: "box", Name: "Build cache", Note: "Rebuilt on the next build", Size: amount(c.Cache.Size, c.Cache.Least), Can: "Nothing to free"}
	if k := c.Cache; k.Idle > 0 {
		cache.Goes, cache.Can, cache.Free = true, "All of it can go", known(k)
		if k.Can < k.Size {
			cache.Can = amount(k.Can, k.Least) + " can go"
		}
	}
	volumes := left(dockerdisk.Volumes, "database", "Volumes without a name", "Left behind by old containers", c.Nameless)
	volumes.Asks = true
	kept := func(icon, name, note string, k dockerdisk.Kind) diskKind {
		return diskKind{Icon: icon, Name: name, Note: note, Size: amount(k.Size, k.Least), Can: "Kept"}
	}
	rows := []diskKind{cache, left(dockerdisk.Images, "layers", "Images without a tag", "Left behind by old builds", c.Loose), volumes,
		kept("layers", "Other images", fmt.Sprintf("%d in use, %d unused", c.Images.Used, c.Images.Count-c.Images.Used), c.Images),
		kept("database", "Volumes with a name", "The databases and uploads of your branches", c.Volumes),
		kept("box", "Containers", "What they wrote outside of the volumes", c.Containers)}
	if v.contents == nil {
		for i := range rows {
			rows[i].Size, rows[i].Can = "\u2026", ""
		}
		rows[3].Note = "With a tag"
		return rows
	}
	rest := v.used()
	for _, k := range []dockerdisk.Kind{c.Cache, c.Loose, c.Images, c.Nameless, c.Volumes, c.Containers} {
		rest -= k.Size
	}
	if rest > 0 && rest >= v.used()/50 {
		rows = append(rows, kept("disk", "The rest", "Logs, and what Docker keeps for itself", dockerdisk.Kind{Size: rest}))
	}
	return rows
}

// Silent says that Docker had no answer to the last count.
func (v diskView) Silent() bool { return v.contents == nil && v.silent && !v.Looking }

// diskScope is one group of environments that `stackfork prune` removes (pruneScopes).
type diskScope struct {
	ID, Name, Note, Command string
	Count                   int
	Size                    string // "" when nobody counted yet
}

func (s *Server) diskScopes(inv inventory.Inventory, c *dockerdisk.Contents) []diskScope {
	all := prune.Known(inv, s.NewStateBase, s.LegacyStateBase)
	scope := func(id, name, note string) diskScope {
		sel := prune.Select(all, pruneScopes[id], 0, time.Time{})
		d := diskScope{ID: id, Name: name, Note: note, Command: "stackfork prune --" + id, Count: len(sel)}
		if c != nil && len(sel) > 0 {
			d.Size = amount(heldBy(sel, c))
		}
		return d
	}
	return []diskScope{
		scope("stopped", "Stopped", "Nothing runs in them"),
		scope("orphaned", "Branch or checkout is gone", "Left behind by a removed worktree"),
		scope("all", "Everything", "Running environments included"),
	}
}

// heldBy is what goes with some environments, as `stackfork prune` counts it: their volumes,
// and the images that stackfork built for them. least says that Docker does not know the size
// of one of them.
func heldBy(sel []prune.Candidate, c *dockerdisk.Contents) (sum int64, least bool) {
	projects, declared := map[string]bool{}, map[string]bool{}
	for _, p := range sel {
		projects[p.Project] = true
		for _, name := range p.Volumes {
			declared[name] = true
		}
		for _, ref := range p.Images {
			if n := c.ImageSize[ref]; n < 0 {
				least = true
			} else {
				sum += n
			}
		}
	}
	for name, v := range c.Volume {
		if projects[v.Project] || declared[name] {
			sum, least = sum+v.Size, least || !v.Known
		}
	}
	return sum, least
}

// amount is a sum of sizes in words. least says that Docker does not know all of them.
func amount(n int64, least bool) string {
	switch {
	case !least:
		return spaceText(n)
	case n == 0:
		return "Not known"
	}
	return spaceText(n) + " or more"
}

// spaceText is a size on a disk, as Docker writes it: 1 GB is 1000 MB.
func spaceText(n int64) string {
	units := []string{"B", "kB", "MB", "GB", "TB"}
	f, i := float64(n), 0
	for ; f >= 999.5 && i < len(units)-1; i++ {
		f /= 1000
	}
	digits := 0
	if i >= 3 && f < 99.95 {
		digits = 1
	}
	return strings.TrimSuffix(fmt.Sprintf("%.*f", digits, f), ".0") + " " + units[i]
}
