package main

import (
	"context"
	"os"

	"github.com/pedropinheiro75/stackfork/internal/engine/image"
)

// Only the sample bytes enter the lower layer. The guest supplies its own
// executable and sets the file name, owner and permissions itself.
func verifiedSample() []byte {
	const (
		pin     = "sha256:46f2847428e41cd8a9577a6238d9e824f125b4bf20011187a42bad4ff2b51a68"
		layer   = "631adb9681934dcc4536e819c4a32b32454e141e1ccd8bedf403a094fb70d9fa"
		cache   = "/image-cache"
		scratch = "/inspection"
	)
	ctx := context.Background()
	check(os.Mkdir(cache, 0700))
	check(os.Mkdir(scratch, 0700))
	check(image.Import(ctx, cache, os.DirFS("/blobs"), pin))
	check(os.RemoveAll("/blobs"))

	var sample []byte
	check(image.InspectLayer(ctx, cache, pin, 0, scratch, func(dir string) error {
		var err error
		sample, err = os.ReadFile(dir + "/sample")
		return err
	}))

	// Corrupt one byte without changing the size. A second inspection must
	// reject the cache before it gives the visitor a directory.
	f, err := os.OpenFile(cache+"/"+pin[7:]+"/"+layer, os.O_WRONLY, 0)
	check(err)
	_, err = f.WriteAt([]byte{'X'}, 512) // First data byte after the USTAR header.
	check(err)
	check(f.Close())
	err = image.InspectLayer(ctx, cache, pin, 0, scratch, func(string) error {
		panic("visited damaged image")
	})
	if err == nil {
		panic("accepted damaged image")
	}
	check(os.Remove(scratch))
	check(os.RemoveAll(cache))
	return sample
}
