package dockerdisk

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

const (
	nameless1 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	nameless2 = "1123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	byHand    = "2123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" // Docker did not make this one up
	long      = `{"Images":[
{"Repository":"acme","Tag":"1","Containers":"2","Size":"900MB","SharedSize":"300MB","UniqueSize":"600MB"},
{"Repository":"old","Tag":"1","Containers":"0","Size":"500MB","SharedSize":"300MB","UniqueSize":"200MB"},
{"Repository":"by-digest","Tag":"<none>","Containers":"0","Size":"10MB","SharedSize":"0B","UniqueSize":"10MB"},
{"Repository":"<none>","Tag":"<none>","Containers":"0","Size":"450MB","SharedSize":"300MB","UniqueSize":"150MB"},
{"Repository":"<none>","Tag":"<none>","Containers":"1","Size":"50MB","SharedSize":"0B","UniqueSize":"50MB"}],
"Containers":[{"Size":"12MB (virtual 1.2GB)","Labels":"a=b,com.docker.compose.project=sf-acme-1","Mounts":"sf-acme-1_data,` + nameless1 + `"},{"Size":"3MB","Labels":"","Mounts":"` + nameless2 + `"}],
"Volumes":[
{"Name":"sf-acme-1_data","Links":"1","Size":"400MB","Labels":"com.docker.compose.volume=data,com.docker.compose.project=sf-acme-1"},
{"Name":"by-hand","Links":"0","Size":"N/A","Labels":""},
{"Name":"shared","Links":"2","Size":"0B","Labels":""},
{"Name":"` + nameless1 + `","Links":"1","Size":"5MB","Labels":"com.docker.volume.anonymous="},
{"Name":"` + byHand + `","Links":"0","Size":"30MB","Labels":"com.docker.compose.project=sf-acme-1,io.example=com.docker.volume.anonymous"},
{"Name":"` + nameless2 + `","Links":"0","Size":"70MB","Labels":"a=b,com.docker.volume.anonymous="}],
"BuildCache":[
{"CacheType":"regular","InUse":"false","Shared":"false","Size":"100MB"},
{"CacheType":"regular","InUse":"false","Shared":"true","Size":"30GB"},
{"CacheType":"exec.cachemount","InUse":"true","Shared":"false","Size":"20MB"},
{"CacheType":"frontend","InUse":"false","Shared":"false","Size":"13MB"},
{"CacheType":"internal","InUse":"false","Shared":"false","Size":"1MB"}]}`
	summary = `{"Type":"Images","Size":"1.4GB","TotalCount":"5"}
{"Type":"Containers","Size":"15MB","TotalCount":"2"}
`
)

// What an image or a container has does not go, and what two of them have counts one time.
func TestContents(t *testing.T) {
	const mb = 1_000_000
	want := Contents{
		Cache:      Kind{Count: 4, Used: 1, Idle: 1, Size: 134 * mb, Can: 100 * mb},
		Loose:      Kind{Count: 2, Used: 1, Idle: 1, Size: 200 * mb, Can: 150 * mb},
		Images:     Kind{Count: 3, Used: 1, Size: 1200 * mb},
		Nameless:   Kind{Count: 2, Used: 1, Idle: 1, Size: 75 * mb, Can: 70 * mb},
		Volumes:    Kind{Count: 4, Used: 2, Size: 430 * mb, Least: true},
		Containers: Kind{Count: 2, Size: 15 * mb},
		Volume: map[string]Volume{
			"sf-acme-1_data": {Project: "sf-acme-1", Size: 400 * mb, Known: true, Used: true}, "by-hand": {}, "shared": {Known: true, Used: true},
			byHand:    {Project: "sf-acme-1", Size: 30 * mb, Known: true},
			nameless1: {Project: "sf-acme-1", Size: 5 * mb, Known: true, Used: true, Nameless: true}, nameless2: {Size: 70 * mb, Known: true, Nameless: true},
		},
		ImageSize: map[string]int64{"acme:1": 600 * mb, "old:1": 200 * mb, "by-digest:<none>": 10 * mb},
	}
	got, err := parseContents(long, summary)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v\n%+v\nwant\n%+v", err, got, want)
	}
	if got.Can() != 320*mb || got.Least() || !got.Idle() {
		t.Error(got.Can(), got.Least(), got.Idle())
	}
	// without the summary the layers that images share count one time as well as it can tell
	if got, err = parseContents(long, "no JSON\n"); err != nil || got.Images.Size != 1110*mb {
		t.Error(got.Images, err)
	}
	if _, err := parseContents("no JSON", summary); err == nil {
		t.Error("no error")
	}
}

// A size that Docker does not know is not 0, and what has no size can go all the same.
func TestContentsWithoutASize(t *testing.T) {
	const mb = 1_000_000
	count := func(long, summary string) Contents {
		t.Helper()
		c, err := parseContents(long, summary)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	volume := func(name, links, size string) string {
		return `{"Name":"` + name + `","Links":"` + links + `","Size":"` + size + `","Labels":"com.docker.volume.anonymous="}`
	}
	c := count(`{"Volumes":[`+volume(nameless1, "0", "N/A")+`]}`, "")
	if c.Nameless != (Kind{Count: 1, Idle: 1, Least: true}) || !c.Least() || !c.Idle() || c.Can() != 0 {
		t.Errorf("%+v", c)
	}
	c = count(`{"Volumes":[`+volume(nameless1, "0", "N/A")+`,`+volume(nameless2, "0", "70MB")+`]}`, "")
	for _, x := range []struct {
		names []string
		sum   int64
		known bool
	}{{nil, 0, true}, {[]string{nameless2}, 70 * mb, true}, {[]string{nameless1}, 0, false}, {[]string{nameless1, nameless2}, 0, false}, {[]string{nameless2, "new"}, 70 * mb, false}} {
		if sum, known := c.SizeOf(x.names); known != x.known || known && sum != x.sum {
			t.Errorf("%q: %d %v", x.names, sum, known)
		}
	}
	if _, known := (*Contents)(nil).SizeOf(nil); known {
		t.Error("nobody counted")
	}
	images := func(own string) string {
		return `{"Images":[{"Repository":"<none>","Tag":"<none>","Containers":"0","UniqueSize":"` + own + `"},{"Repository":"a","Tag":"1","Containers":"0","Size":"7MB","SharedSize":"N/A","UniqueSize":"N/A"}]}`
	}
	c = count(images("N/A"), "")
	if c.Loose != (Kind{Count: 1, Idle: 1, Least: true}) || c.Images != (Kind{Count: 1, Least: true}) || c.ImageSize["a:1"] != -1 || !c.Least() || !c.Idle() {
		t.Errorf("%+v", c)
	}
	// the summary knows the images all the same
	if c = count(images("2MB"), `{"Type":"Images","Size":"12MB"}`); c.Images != (Kind{Count: 1, Size: 10 * mb}) || c.Least() {
		t.Errorf("%+v", c)
	}
	if c = count(images("2MB"), `{"Type":"Images","Size":"N/A"}`); !c.Images.Least {
		t.Errorf("%+v", c)
	}
	c = count(`{"BuildCache":[{"Size":"N/A"}],"Containers":[{"Size":"N/A"}]}`, "")
	if c.Cache != (Kind{Count: 1, Idle: 1, Least: true}) || !c.Least() || c.Containers != (Kind{Count: 1, Least: true}) {
		t.Errorf("%+v", c)
	}
	// an empty record of a build is nothing to take away
	if c = count(`{"BuildCache":[{"Size":"0B"}]}`, ""); c.Idle() || c.Cache.Count != 1 {
		t.Errorf("%+v", c)
	}
}

// Only what Docker removed leaves a count, and nobody else sees it.
func TestWithout(t *testing.T) {
	const mb = 1_000_000
	c, err := parseContents(long, summary)
	if err != nil {
		t.Fatal(err)
	}
	if left := c.Without(Freed{Kind: Cache}); left.Cache != (Kind{Count: 3, Used: 1, Size: 34 * mb}) || left.Loose != c.Loose || left.Nameless != c.Nameless {
		t.Errorf("%+v", left)
	}
	if left := c.Without(Freed{Kind: Images}); left.Loose != (Kind{Count: 1, Used: 1, Size: 50 * mb}) || left.Images != c.Images {
		t.Errorf("%+v", left)
	}
	left := c.Without(Freed{Kind: Volumes, Names: []string{nameless2, "new"}})
	if left.Nameless != (Kind{Count: 1, Used: 1, Size: 5 * mb}) || left.Volumes != c.Volumes || len(left.Volume) != 5 || left.Can() != 250*mb {
		t.Errorf("%+v", left)
	}
	// one that a container had when Docker counted
	if left = c.Without(Freed{Kind: Volumes, Names: []string{nameless1}}); left.Nameless != (Kind{Count: 1, Idle: 1, Size: 70 * mb, Can: 70 * mb}) {
		t.Errorf("%+v", left)
	}
	if left = c.Without(Freed{Kind: Volumes}); !reflect.DeepEqual(left, c) || len(c.Volume) != 6 {
		t.Errorf("nothing went: %+v", left)
	}
}

// fakeDocker writes each call to the file asked, and answers with the lines of a script.
func fakeDocker(t *testing.T, script string) (asked func() []string) {
	t.Helper()
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\necho \"$*\" >> \"$DOCKER_TEST_DIR/asked\"\n"+script)
	t.Setenv("DOCKER_TEST_DIR", bin)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		b, _ := os.ReadFile(filepath.Join(bin, "asked"))
		os.Remove(filepath.Join(bin, "asked"))
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

func TestCount(t *testing.T) {
	asked := fakeDocker(t, `case "$*" in *-v*) cat "$DOCKER_TEST_DIR/long" ;; *) echo '{"Type":"Images","Size":"1.4GB"}' ;; esac`)
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(os.Getenv("DOCKER_TEST_DIR"), "long"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(long)
	if c, err := Count(context.Background()); err != nil || c.Images.Size != 1_200_000_000 || c.Volumes.Count != 4 {
		t.Errorf("%+v %v", c, err)
	}
	if calls := asked(); len(calls) != 2 {
		t.Errorf("%q", calls)
	}
	write("{")
	if _, err := Count(context.Background()); err == nil {
		t.Error("half an answer is none")
	}
	// an old engine that has the other question already
	fakeDocker(t, `cd "$DOCKER_TEST_DIR"; case "$*" in *-v*) [ -e second ] || { touch second; echo "a disk usage operation is already running" >&2; exit 1; }; echo '{"BuildCache":[{"Size":"7MB"}]}' ;; esac`)
	if c, err := Count(context.Background()); err != nil || c.Cache.Can != 7_000_000 {
		t.Errorf("%+v %v", c, err)
	}
	fakeDocker(t, "exit 1")
	if _, err := Count(context.Background()); err == nil || !strings.HasPrefix(err.Error(), "docker system df: ") {
		t.Error(err)
	}
}

// Free takes the kinds that somebody asked for, and never a volume with a name.
func TestFree(t *testing.T) {
	many := make([]string, 150)
	for i := range many {
		many[i] = fmt.Sprintf("%012x%052x", i, i)
	}
	script := `case "$*" in
builder*) printf 'ID\tRECLAIMABLE\nabc\ttrue\nTotal:\t9.6GB\n' ;;
image*) echo 'Deleted Images:'; echo 'Total reclaimed space: 1.8GB' ;;
"volume ls"*label=com.docker.volume.anonymous*) echo app_data; printf '%s\n' ` + strings.Join(many, " ") + ` ;;
"volume rm"*) shift 2; for v in "$@"; do if [ "$v" = "$DOCKER_TEST_BUSY" ]; then echo "volume is in use" >&2; else echo "$v"; fi; done; case "$*" in *"${DOCKER_TEST_BUSY:-none}"*) exit 1 ;; esac ;;
esac`
	asked := fakeDocker(t, script)
	const list = "volume ls -q --filter dangling=true --filter label=com.docker.volume.anonymous"
	cache := Freed{Kind: Cache, Text: "build cache: Total:\t9.6GB", Size: 9_600_000_000}
	images := Freed{Kind: Images, Text: "dangling images: Total reclaimed space: 1.8GB", Size: 1_800_000_000}
	volumes := Freed{Kind: Volumes, Text: "anonymous volumes no container uses: 150 removed (named volumes kept)", Names: many}
	for _, c := range []struct {
		kinds []string
		want  []Freed
		calls []string
	}{
		{nil, []Freed{cache, images, volumes}, []string{"builder prune -f", "image prune -f", list, "volume rm", "volume rm"}},
		{[]string{Cache}, []Freed{cache}, []string{"builder prune -f"}},
		{[]string{Images}, []Freed{images}, []string{"image prune -f"}},
		{[]string{Volumes}, []Freed{volumes}, []string{list, "volume rm", "volume rm"}},
	} {
		got, err := Free(context.Background(), nil, c.kinds...)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: %+v %v", c.kinds, got, err)
		}
		calls, removed := asked(), 0
		for i, call := range calls {
			if names, ok := strings.CutPrefix(call, "volume rm "); ok {
				calls[i] = "volume rm"
				removed += len(strings.Fields(names))
				if strings.Contains(names, "app_data") {
					t.Fatal("a volume with a name")
				}
			}
		}
		if !reflect.DeepEqual(calls, c.calls) || removed != volumesOf(c.want) {
			t.Errorf("%v: %q, %d volumes", c.kinds, calls, removed)
		}
	}
	// only what a person agreed to lose: a part of a name is no name
	got, err := Free(context.Background(), []string{many[3], many[7], many[9][:12], "app_data", nameless1}, Volumes)
	if names := strings.TrimPrefix(strings.Join(asked(), "\n"), list+"\nvolume rm "); err != nil || len(got) != 1 || !reflect.DeepEqual(got[0].Names, []string{many[3], many[7]}) || names != many[3]+" "+many[7] {
		t.Errorf("%+v %v %q", got, err, names)
	}
	if got, err = Free(context.Background(), []string{}); err != nil || len(got) != 3 || len(got[2].Names) != 0 || strings.Contains(strings.Join(asked(), "\n"), "volume rm") {
		t.Errorf("nobody was asked: %+v %v", got, err)
	}
	// one that a container has again stays, and the others go
	t.Setenv("DOCKER_TEST_BUSY", many[20])
	got, err = Free(context.Background(), nil, Volumes)
	if len(got) != 1 || len(got[0].Names) != 149 || slices.Contains(got[0].Names, many[20]) || err == nil || err.Error() != "docker volume rm: volume is in use" {
		t.Errorf("%+v %v", got, err)
	}
	fakeDocker(t, `case "$*" in builder*) exit 1 ;; esac`)
	if got, err := Free(context.Background(), nil); err == nil || err.Error() != "docker builder prune: exit status 1" || len(got) != 0 {
		t.Errorf("%+v %v", got, err)
	}
	fakeDocker(t, `case "$*" in volume*) exit 1 ;; esac`)
	if got, err := Free(context.Background(), nil); err == nil || len(got) != 2 {
		t.Errorf("%+v %v", got, err)
	}
	fakeDocker(t, "exit 0")
	if got, err := Free(context.Background(), nil); err != nil || len(got) != 3 || got[0].Text != "build cache: nothing to reclaim" || len(got[2].Names) != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

func volumesOf(f []Freed) (n int) {
	for _, x := range f {
		n += len(x.Names)
	}
	return n
}
