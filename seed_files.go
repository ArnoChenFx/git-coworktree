package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix" //nolint:depguard // x/sys is a declared dependency; it opens and checks files relative to a directory.

	"go.dw1.io/git-coworktree/internal/reflink" //nolint:depguard // the module's own clone primitive; depguard's default list denies every non-stdlib import.
)

// batch is the files of one directory, which a worker clones with one open
// source directory and one open destination directory.
type batch struct {
	dir   string // slash-separated, relative to the worktree root; "." for the root
	files []seedFile
}

// groupByDir groups files by directory, in the order of the directories' paths.
func groupByDir(files []seedFile) []batch {
	byDir := map[string][]seedFile{}

	for _, file := range files {
		dir := path.Dir(file.path)
		byDir[dir] = append(byDir[dir], file)
	}

	batches := make([]batch, 0, len(byDir))
	for dir, group := range byDir {
		batches = append(batches, batch{dir: dir, files: group})
	}

	slices.SortFunc(batches, func(a, b batch) int { return strings.Compare(a.dir, b.dir) })

	return batches
}

// stopper records the first error that stops seeding. Workers poll it between
// files.
type stopper struct {
	once    sync.Once
	err     error
	stopped atomic.Bool
}

func (s *stopper) stop(err error) {
	s.once.Do(func() {
		s.err = err
		s.stopped.Store(true)
	})
}

// cloneRun is one pass of the workers over the batches.
type cloneRun struct {
	clone   cloneFunc
	umask   os.FileMode
	srcRoot *os.Root
	dstRoot *os.Root
	stopper stopper

	// probed is set by the first clone that succeeds. Until then, an
	// "unsupported" error means the file system can't clone at all; afterwards
	// it's one file's problem, such as a btrfs file with NOCOW set.
	probed *atomic.Bool

	mu     sync.Mutex
	cloned []string
}

// cloneFiles clones the files with seedWorkers workers and returns the paths
// that were cloned and kept, sorted. An error from the first clone that means
// the file system can't clone wraps errNoClone. A per-file failure after that
// isn't an error: the file is left for git.
func (s *seeder) cloneFiles(ctx context.Context, files []seedFile, probed *atomic.Bool) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}

	// Every read of the source goes through its root, and every write to the
	// new worktree through its own, so a symlink in either tree can't lead out
	// of it.
	srcRoot, err := os.OpenRoot(s.src.root)
	if err != nil {
		return nil, fmt.Errorf("open the source worktree: %w", err)
	}

	defer func() { _ = srcRoot.Close() }()

	dstRoot, err := os.OpenRoot(s.dst.dir)
	if err != nil {
		return nil, fmt.Errorf("open the new worktree: %w", err)
	}

	defer func() { _ = dstRoot.Close() }()

	batches := groupByDir(files)

	err = createDirs(ctx, dstRoot, batches)
	if err != nil {
		return nil, err
	}

	run := cloneRun{
		clone: s.clone, umask: s.umask, srcRoot: srcRoot, dstRoot: dstRoot,
		stopper: stopper{once: sync.Once{}, err: nil, stopped: atomic.Bool{}},
		probed:  probed, mu: sync.Mutex{}, cloned: nil,
	}
	jobs := make(chan batch)

	var pool sync.WaitGroup

	for range s.workers {
		pool.Go(func() {
			for work := range jobs {
				run.cloneBatch(ctx, work)
			}
		})
	}

	for _, work := range batches {
		if run.stopper.stopped.Load() || ctx.Err() != nil {
			break
		}

		jobs <- work
	}

	close(jobs)
	pool.Wait()

	slices.Sort(run.cloned)

	return run.cloned, run.stopper.err
}

// createDirs creates the directory of every batch in root. It runs serially,
// so that two workers never race to create the same parent. Git asks mkdir(2)
// for the same mode and lets the umask apply.
func createDirs(ctx context.Context, root *os.Root, batches []batch) error {
	for _, work := range batches {
		if ctx.Err() != nil {
			return fmt.Errorf("seeding canceled: %w", context.Cause(ctx))
		}

		err := root.MkdirAll(work.dir, permDir)
		if err != nil {
			return fmt.Errorf("create directory: %w", err)
		}
	}

	return nil
}

// cloneBatch clones the files of one directory.
func (r *cloneRun) cloneBatch(ctx context.Context, work batch) {
	if ctx.Err() != nil {
		return
	}

	srcDir, err := r.srcRoot.Open(work.dir)
	if err != nil {
		// The directory changed since the listing. Git writes its files.
		return
	}

	defer func() { _ = srcDir.Close() }()

	dstDir, err := r.dstRoot.Open(work.dir)
	if err != nil {
		r.stopper.stop(fmt.Errorf("open directory: %w", err))

		return
	}

	defer func() { _ = dstDir.Close() }()

	kept := make([]string, 0, len(work.files))

	for _, file := range work.files {
		if r.stopper.stopped.Load() || ctx.Err() != nil {
			break
		}

		stays, err := r.cloneFile(srcDir, dstDir, file)
		if err != nil {
			r.stopper.stop(err)

			break
		}

		if stays {
			kept = append(kept, file.path)
		}
	}

	r.mu.Lock()
	r.cloned = append(r.cloned, kept...)
	r.mu.Unlock()
}

// cloneFile clones one file and reports whether the clone stays. It returns an
// error only for a failure that stops seeding.
func (r *cloneRun) cloneFile(srcDir, dstDir *os.File, file seedFile) (bool, error) {
	name := path.Base(file.path)
	want := file.perm() &^ r.umask

	src := openCloneSource(srcDir, name, file.size, want)
	if src == nil {
		return false, nil
	}

	defer func() { _ = src.Close() }()

	err := r.clone(src, dstDir, name, file.perm())

	switch {
	case err == nil:
		r.probed.Store(true)
	case reflink.IsNoSpace(err):
		return false, fmt.Errorf("clone %s: %w", file.path, err)
	case reflink.IsUnsupported(err) && !r.probed.Load():
		return false, fmt.Errorf("%w: %w", errNoClone, err)
	default:
		return false, nil
	}

	return keepClone(dstDir, name, file.size, want)
}

// openCloneSource opens the source file name in dir if it can be cloned, and
// returns nil otherwise. It must be a regular file (never a symlink: the
// open fails on one) that has the blob's size and what git would give it in
// mode, BSD flags and extended attributes, because a clone copies all of them.
func openCloneSource(dir *os.File, name string, size int64, want os.FileMode) *os.File {
	// O_NONBLOCK keeps open(2) from waiting on a FIFO that replaced the file.
	const flags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK

	srcFD, err := unix.Openat(int(dir.Fd()), name, flags, 0)
	if err != nil {
		return nil
	}

	var stat unix.Stat_t

	err = unix.Fstat(srcFD, &stat)
	if err != nil || !matchesCheckout(&stat, size, want) || !xattrsCloneSafe(srcFD) {
		_ = unix.Close(srcFD)

		return nil
	}

	return os.NewFile(uintptr(srcFD), name)
}

// keepClone checks the clone that was just made, name in dir, and removes it
// unless it matches what a checkout would create. The source can change between
// its check and the clone, and a clone with other content, size, mode or flags
// could pass git's refresh: under "text=auto eol=lf", a CRLF file whose blob has
// LF does. It reports whether the clone stays.
func keepClone(dir *os.File, name string, size int64, want os.FileMode) (bool, error) {
	dirFD := int(dir.Fd())

	var stat unix.Stat_t

	err := unix.Fstatat(dirFD, name, &stat, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil && matchesCheckout(&stat, size, want) {
		return true, nil
	}

	err = unix.Unlinkat(dirFD, name, 0)
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return false, fmt.Errorf("remove the clone of %s: %w", name, err)
	}

	return false, nil
}

// matchesCheckout reports whether stat describes the file that git's checkout
// creates for a blob of the given size: a regular file with exactly the
// permission bits want, no setuid, setgid or sticky bit, and no BSD flags.
func matchesCheckout(stat *unix.Stat_t, size int64, want os.FileMode) bool {
	mode := modeBits(stat.Mode)

	return mode&unix.S_IFMT == unix.S_IFREG &&
		stat.Size == size &&
		mode&0o7777 == uint32(want) &&
		!hasBSDFlags(stat)
}

// modeBits widens Stat_t.Mode, whose type differs between platforms.
func modeBits[T ~uint16 | ~uint32](mode T) uint32 {
	return uint32(mode)
}
