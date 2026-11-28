//go:build darwin

package main

import "context"

// newOpener opens the worktree whose root is dir as a base, which opens a
// directory with one openat(2) call and O_NOFOLLOW_ANY, as the directory pass
// does.
func newOpener(dir string) (dirOpener, error) { //nolint:ireturn // The opener varies.
	b, err := openBase(dir)
	if err != nil {
		return nil, err
	}

	return b, nil
}

func (b *base) makeDirs(ctx context.Context, batches []batch) error {
	return makeDirsAt(ctx, b.fd, batches)
}
