package outline

import (
	"context"
	"fmt"

	gts "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

// parse delegates to LangEntry.ParseContext with panic isolation, retaining
// cooperative cancellation, ccore table-v1 routing, and Go EOF final-declaration
// recovery.
func parse(ctx context.Context, src []byte, entry grammars.LangEntry) (tree *gts.Tree, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			if tree != nil {
				tree.Release()
				tree = nil
			}
			err = fmt.Errorf("gotreesitter panic in %s parser: %v", entry.Name, recovered)
		}
	}()
	return entry.ParseContext(ctx, src)
}
