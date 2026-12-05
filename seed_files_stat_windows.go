package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
)

// openCheckoutFile opens the file name in dir if it looks like the file that
// git's checkout would leave. On Windows there is no O_NOFOLLOW openat; the
// opener already confined the directory through [os.Root].
func openCheckoutFile(dir *os.File, name string, size int64, want os.FileMode) *os.File {
	file, err := os.Open(filepath.Join(dir.Name(), name)) //nolint:gosec // under caller's directory
	if err != nil {
		return nil
	}

	info, err := file.Stat()
	if err != nil || !isCheckoutInfo(info, size, want) {
		_ = file.Close()
		return nil
	}

	return file
}

func isCheckoutInfo(info os.FileInfo, size int64, _ os.FileMode) bool {
	if info == nil || !info.Mode().IsRegular() {
		return false
	}
	// size < 0 means "ignore size" (line-ending conversion makes the working
	// tree larger than the blob).
	if size >= 0 && info.Size() != size {
		return false
	}
	return true
}

func (s *seeder) removeMismatchedClones(ctx context.Context, files []seedFile) error {
	if len(files) == 0 {
		return nil
	}

	dirs, err := newOpener(s.dst.dir)
	if err != nil {
		return err
	}
	defer dirs.close()

	for _, work := range groupByDir(files) {
		if ctx.Err() != nil {
			return fmt.Errorf("seeding canceled: %w", context.Cause(ctx))
		}
		if err := removeMismatchedBatch(dirs, work, s.umask); err != nil {
			return err
		}
	}

	return nil
}

func removeMismatchedBatch(dirs dirOpener, work batch, umask os.FileMode) error {
	dir, err := dirs.openDir(work.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer dir.Close()

	for _, file := range work.files {
		name := path.Base(file.path)
		want := file.perm() &^ umask
		p := filepath.Join(dir.Name(), name)
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("stat %s: %w", file.path, err)
		}
		if isCheckoutInfo(info, file.size, want) {
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove mismatched %s: %w", file.path, err)
		}
	}

	return nil
}

func keepClone(dir *os.File, name string, size int64, want os.FileMode) (bool, error) {
	p := filepath.Join(dir.Name(), name)
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat clone %s: %w", name, err)
	}
	if isCheckoutInfo(info, size, want) {
		return true, nil
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove bad clone %s: %w", name, err)
	}
	return false, nil
}
