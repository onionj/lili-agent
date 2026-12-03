package channel

import "context"

type destinationKey struct{}

type Destination struct {
	Channel string
	Chat    string
	Topic   string
}

func WithDestination(ctx context.Context, d Destination) context.Context {
	return context.WithValue(ctx, destinationKey{}, d)
}

func DestinationFromContext(ctx context.Context) Destination {
	d, _ := ctx.Value(destinationKey{}).(Destination)
	if d.Channel == "" {
		return Destination{Channel: WebID}
	}
	return d
}
