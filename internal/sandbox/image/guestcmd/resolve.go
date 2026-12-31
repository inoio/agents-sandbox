package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxSymlinkHops bounds how many redirects a path's symlink chain may follow,
// the bound the kernel applies before it reports a loop.
const maxSymlinkHops = 40

var readlinkPath = os.Readlink

// runResolve reads NUL-delimited absolute paths on stdin and answers, for each
// path in input order, its canonical location and its redirecting symlink,
// NUL-delimited. A path whose final target is missing — a dangling link, or a
// link whose target passes through a regular file — resolves to where the
// link points, and a link chain that never settles stops at its hop bound, so
// no broken symlink fails the whole answer. A path that cannot be probed at
// all fails the verb.
func runResolve(arguments []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(arguments) > 0 {
		_, _ = fmt.Fprintln(stderr, "invalid request")
		return exitFailure
	}
	paths, err := readResolvePaths(stdin)
	if err != nil {
		return reportResolveFailure(stderr, err)
	}
	var reply bytes.Buffer
	for _, path := range paths {
		resolved, symlink, err := resolvePath(path)
		if err != nil {
			return reportResolveFailure(stderr, err)
		}
		reply.WriteString(resolved)
		reply.WriteByte(0)
		reply.WriteString(symlink)
		reply.WriteByte(0)
	}
	if _, err := stdout.Write(reply.Bytes()); err != nil {
		return reportResolveFailure(stderr, err)
	}
	return exitOK
}

// reportResolveFailure reports why the resolution of a path failed; the caller
// cannot tell which path of a failed answer is safe, so nothing is answered.
func reportResolveFailure(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "resolve failed: %v\n", err)
	return exitFailure
}

// readResolvePaths reads the NUL-delimited paths. A path that is not absolute
// is refused by resolvePath, which the launcher's resolution always sends
// absolute paths to.
func readResolvePaths(stdin io.Reader) ([]string, error) {
	request, err := io.ReadAll(stdin)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(string(bytes.TrimSuffix(request, []byte{0})), "\x00")
	paths := make([]string, len(fields))
	copy(paths, fields)
	return paths, nil
}

// resolvePath reports path's canonical location — the canonicalized existing
// prefix of its components followed by the raw missing remainder — and the
// deepest component of the requested path that is a symlink, "" when there is
// none. Symlink components resolve through Readlink while their targets keep
// resolving; every link of the requested path itself is recorded when the
// walk reaches it.
func resolvePath(path string) (string, string, error) {
	if !filepath.IsAbs(path) {
		return "", "", fmt.Errorf("%q is not an absolute path", path)
	}
	remaining := strings.Split(strings.TrimPrefix(path, "/"), "/")
	walk := resolveWalk{
		current:   "/",
		remaining: remaining,
		rawLeft:   len(remaining),
		symlink:   "",
		hops:      0,
		raw:       false,
	}
	return walk.resolve()
}

// resolveWalk is one path walk's state: the resolved prefix in current, the
// components still to walk, the raw-path components the walk still owes, the
// deepest raw-path link it found, and the link hops it paid. A component is
// part of the requested path while the walk still sees nothing else: a link's
// target and its components are walked first, so once the walk consumes them
// the whole remaining tail belongs to the requested path again. Recording
// these raw links keeps the requested path's deepest one, the last the walk
// reaches.
type resolveWalk struct {
	current   string
	remaining []string
	rawLeft   int
	symlink   string
	hops      int
	// raw marks the component step consumed as part of the requested path.
	raw bool
}

// resolve runs the walk to its answer; the error names a component the walk
// could not probe.
func (w *resolveWalk) resolve() (string, string, error) {
	for len(w.remaining) > 0 {
		if err := w.step(); err != nil {
			return "", "", err
		}
	}
	return w.current, w.symlink, nil
}

// step consumes the next raw or link-target component. Dot components are
// path noise, a ".." climbs the resolved prefix, and a root marker from an
// absolute symlink target restarts the walk at the root.
func (w *resolveWalk) step() error {
	component := w.remaining[0]
	w.remaining = w.remaining[1:]
	w.raw = w.rawLeft == len(w.remaining)+1
	if w.raw {
		w.rawLeft--
	}
	switch component {
	case "", ".":
		// Dot components are path noise, not directory entries.
	case "..":
		w.current = parentOf(w.current)
	case "/":
		// A marker from an absolute symlink target: restart at the root.
		w.current = "/"
	default:
		return w.stepInto(component)
	}
	return nil
}

// stepInto resolves one component lookup at its on-disk location next: a
// directory advances the resolved prefix and a link is followed, while a
// component the walk cannot follow — its tail does not exist, or the walk hit
// its link hop bound — ends the walk with the leftover components joined onto
// the prefix as written, losing nothing the kernel could follow either.
func (w *resolveWalk) stepInto(component string) error {
	next := joinChild(w.current, component)
	info, err := lstatPath(next)
	switch {
	case missingComponent(err):
		w.joinLeftover(append([]string{component}, w.remaining...))
		return nil
	case err != nil:
		return fmt.Errorf("could not check %s: %w", next, err)
	case info.Mode()&os.ModeSymlink == 0:
		w.current = next
		return nil
	}
	if w.raw {
		w.symlink = next
	}
	if w.hops >= maxSymlinkHops {
		w.joinLeftover(append([]string{component}, w.remaining...))
		return nil
	}
	w.hops++
	target, err := readlinkPath(next)
	if err != nil {
		return fmt.Errorf("could not read %s: %w", next, err)
	}
	w.followComponent(target)
	return nil
}

// followComponent queues a link target's components in front of what is still
// to walk; an absolute target restarts the walk at the root.
func (w *resolveWalk) followComponent(target string) {
	targetComponents := splitComponents(target)
	if filepath.IsAbs(target) {
		w.remaining = append([]string{"/"}, append(targetComponents, w.remaining...)...)
		return
	}
	w.remaining = append(targetComponents, w.remaining...)
}

// joinLeftover ends the walk on the leftover components, which the walk left
// unresolvable — their tail does not exist, or its resolution hit the hop
// bound — so only the dot components clean up and no further lookups are
// paid.
func (w *resolveWalk) joinLeftover(leftover []string) {
	w.remaining = nil
	w.current = lexicalTail(w.current, leftover)
}

// missingComponent reports whether a lookup failure leaves nothing to follow:
// a component that does not exist, or one the kernel cannot reach because the
// walk passes through a regular file (ENOTDIR), such as a dangling link whose
// target runs through a file. The tail resolves like anything else that is
// missing, onto the resolved prefix.
func missingComponent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// lexicalTail joins the components the walk could not resolve onto the
// resolved prefix without further filesystem lookups: what the walk left does
// not exist (or its resolution hit the hop bound), so only the dot components
// clean up.
func lexicalTail(current string, components []string) string {
	for _, component := range components {
		switch component {
		case "", ".", "/":
		case "..":
			current = parentOf(current)
		default:
			current = joinChild(current, component)
		}
	}
	return current
}

// splitComponents splits a symlink target into the walk's components; the
// target may stay relative to the link, whose walk position the caller keeps.
func splitComponents(target string) []string {
	return strings.Split(strings.TrimPrefix(target, "/"), "/")
}

// joinChild extends a resolved directory by one component, which never carries
// a separator or a dot component again.
func joinChild(parent, component string) string {
	return filepath.Join(parent, component)
}

// parentOf returns the directory above an absolute path; "/" stays above "/".
func parentOf(path string) string {
	return filepath.Dir(path)
}
