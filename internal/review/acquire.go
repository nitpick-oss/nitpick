package review

import (
	"context"

	"github.com/nitpick-oss/nitpick/internal/sem"
)

// acquire is sem.Acquire under the name the review stages already use.
func acquire(ctx context.Context, s chan struct{}) (release func(), err error) {
	return sem.Acquire(ctx, s)
}
