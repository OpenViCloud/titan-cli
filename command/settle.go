package command

import (
	"context"
	"time"

	"github.com/OpenViCloud/titan-cli/wait"
)

// PollInterval is how often a --wait reads the API again.
const PollInterval = 5 * time.Second

// Settle reads a resource until it is gone (read returns nil) or busy says it is no longer in the status of the request
// it waits on, and returns the last read, nil when gone. On wait.ErrTimeout the last read comes back with the error.
func Settle[T any](ctx context.Context, clock wait.Clock, timeout time.Duration, read func(context.Context) (*T, error), busy func(*T) bool) (*T, error) {
	var last *T
	err := wait.Until(ctx, clock, timeout, PollInterval, func(ctx context.Context) (bool, error) {
		item, err := read(ctx)
		if err != nil {
			return false, err
		}
		last = item
		return item == nil || !busy(item), nil
	})
	return last, err
}
