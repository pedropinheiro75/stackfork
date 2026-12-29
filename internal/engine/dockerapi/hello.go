package dockerapi

import "context"

// HelloReference is the image field that Docker CLI 29.8.2 sends for
// `docker run --rm hello-world`. It's a name and not a digest, so it proves
// nothing about the content. The owner chooses and checks the image itself.
const HelloReference = "hello-world"

// NewHelloJob is NewJob for that one literal name. It refuses every other
// spelling, such as a tag, a registry or a digest, and NewJob still refuses
// this one.
func NewHelloJob(ctx context.Context, run func(context.Context) (Result, error)) (*Job, error) {
	if run == nil {
		return nil, errJob
	}
	return newJob(ctx, HelloReference, run), nil
}
