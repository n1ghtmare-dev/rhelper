//go:build !windows

package ops

import (
	"context"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// execWarm: shells start quickly here, nothing is kept warm.
func execWarm(ctx, tctx context.Context, a proto.ExecArgs) (any, bool) { return nil, false }
