package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

var (
	lchown      = os.Lchown
	lookupUser  = user.Lookup
	lookupGroup = user.LookupGroup
)

func runFS(args []string, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: agents-sandbox-guest <verb> [flags] [arguments...]")
		return exitUsage
	}
	switch args[0] {
	case "chmod":
		return runChmod(args[1:], stderr)
	case "chown":
		return runChown(args[1:], stderr)
	case "mkdir":
		return runMkdir(args[1:], stderr)
	case "ln":
		return runLn(args[1:], stderr)
	default:
		_, _ = fmt.Fprintln(stderr, "usage: agents-sandbox-guest <verb> [flags] [arguments...]")
		return exitUsage
	}
}

func newFSFlagSet(verb, usage string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(verb, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "usage: agents-sandbox-guest %s %s\n", verb, usage)
	}
	return flags
}

func parseFSFlags(flags *flag.FlagSet, args []string, stderr io.Writer) ([]string, int, bool) {
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, exitUsage, false
		}
		return nil, invalidFSRequest(stderr), false
	}
	return flags.Args(), 0, true
}

func invalidFSRequest(stderr io.Writer) int {
	_, _ = fmt.Fprintln(stderr, "invalid request")
	return exitUsage
}

func runChmod(args []string, stderr io.Writer) int {
	flags := newFSFlagSet("chmod", "<octal-mode> <path>...", stderr)
	arguments, code, ok := parseFSFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(arguments) < 2 {
		return invalidFSRequest(stderr)
	}
	mode, valid := parseFSMode(arguments[0])
	if !valid {
		return invalidFSRequest(stderr)
	}
	paths := arguments[1:]
	if slices.Contains(paths, "") {
		return invalidFSRequest(stderr)
	}
	var firstErr error
	for _, path := range paths {
		if err := os.Chmod(path, mode); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return reportFSFailure(stderr, "chmod", firstErr)
	}
	return exitOK
}

func parseFSMode(raw string) (os.FileMode, bool) {
	if raw == "" {
		return 0, false
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '7' {
			return 0, false
		}
	}
	value, err := strconv.ParseUint(raw, 8, 32)
	if err != nil || value > 0o777 {
		return 0, false
	}
	return os.FileMode(value), true
}

func runChown(args []string, stderr io.Writer) int {
	flags := newFSFlagSet("chown", "[--recursive] <user:group> <path>...", stderr)
	recursive := flags.Bool("recursive", false, "change ownership recursively")
	arguments, code, ok := parseFSFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(arguments) < 2 {
		return invalidFSRequest(stderr)
	}
	spec, valid := parseOwner(arguments[0])
	if !valid {
		return invalidFSRequest(stderr)
	}
	paths := arguments[1:]
	if slices.Contains(paths, "") {
		return invalidFSRequest(stderr)
	}
	resolvedUID, resolvedGID, err := resolveOwner(spec)
	if err != nil {
		return reportFSFailure(stderr, "chown", err)
	}
	var firstErr error
	for _, path := range paths {
		if err := chownTree(resolvedUID, resolvedGID, *recursive, path); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return reportFSFailure(stderr, "chown", firstErr)
	}
	return exitOK
}

type ownerSpec struct {
	user  string
	group string
}

func parseOwner(raw string) (ownerSpec, bool) {
	userPart, groupPart, found := strings.Cut(raw, ":")
	if !found || userPart == "" || groupPart == "" || strings.Contains(groupPart, ":") {
		return ownerSpec{}, false
	}
	return ownerSpec{user: userPart, group: groupPart}, true
}

func resolveOwner(spec ownerSpec) (int, int, error) {
	uid, err := resolveUserID(spec.user)
	if err != nil {
		return 0, 0, err
	}
	gid, err := resolveGroupID(spec.group)
	if err != nil {
		return 0, 0, err
	}
	return uid, gid, nil
}

func resolveUserID(userPart string) (int, error) {
	if id, ok := parseNumericID(userPart); ok {
		return id, nil
	}
	account, err := lookupUser(userPart)
	if err != nil {
		return 0, err
	}
	id, err := strconv.Atoi(account.Uid)
	if err != nil || id < 0 {
		return 0, errors.New("invalid user id")
	}
	return id, nil
}

func resolveGroupID(groupPart string) (int, error) {
	if id, ok := parseNumericID(groupPart); ok {
		return id, nil
	}
	group, err := lookupGroup(groupPart)
	if err != nil {
		return 0, err
	}
	id, err := strconv.Atoi(group.Gid)
	if err != nil || id < 0 {
		return 0, errors.New("invalid group id")
	}
	return id, nil
}

func parseNumericID(raw string) (int, bool) {
	if raw == "" {
		return 0, false
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	id, err := strconv.Atoi(raw)
	if err != nil || id < 0 {
		return 0, false
	}
	return id, true
}

func chownTree(uid, gid int, recursive bool, path string) error {
	if !recursive {
		return lchown(path, uid, gid)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if chownErr := lchown(path, uid, gid); chownErr != nil {
		return chownErr
	}
	if !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	var firstErr error
	for _, entry := range entries {
		if err := chownTree(uid, gid, true, filepath.Join(path, entry.Name())); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func runMkdir(args []string, stderr io.Writer) int {
	flags := newFSFlagSet("mkdir", "<path>...", stderr)
	arguments, code, ok := parseFSFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(arguments) == 0 || slices.Contains(arguments, "") {
		return invalidFSRequest(stderr)
	}
	var firstErr error
	for _, path := range arguments {
		//nolint:gosec // mkdir -p semantics: created parents stay traversable by the runtime user.
		if err := os.MkdirAll(path, 0o755); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return reportFSFailure(stderr, "mkdir", firstErr)
	}
	return exitOK
}

func runLn(args []string, stderr io.Writer) int {
	flags := newFSFlagSet("ln", "<target> <link>", stderr)
	arguments, code, ok := parseFSFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(arguments) != 2 || arguments[0] == "" || arguments[1] == "" {
		return invalidFSRequest(stderr)
	}
	if err := replaceSymlink(arguments[0], arguments[1]); err != nil {
		return reportFSFailure(stderr, "ln", err)
	}
	return exitOK
}

func replaceSymlink(target, link string) error {
	info, err := os.Lstat(link)
	if err == nil {
		if info.IsDir() {
			return &os.PathError{Op: "symlink", Path: link, Err: syscall.EISDIR}
		}
		if removeErr := os.Remove(link); removeErr != nil {
			return removeErr
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Symlink(target, link)
}

func reportFSFailure(stderr io.Writer, verb string, err error) int {
	detail := ""
	switch {
	case errors.Is(err, fs.ErrPermission):
		detail = "permission denied"
	case errors.Is(err, fs.ErrNotExist):
		detail = "not found"
	case errors.Is(err, syscall.EISDIR):
		detail = "is a directory"
	}
	if detail == "" {
		_, _ = fmt.Fprintf(stderr, "%s failed\n", verb)
	} else {
		_, _ = fmt.Fprintf(stderr, "%s failed: %s\n", verb, detail)
	}
	return exitFailure
}
