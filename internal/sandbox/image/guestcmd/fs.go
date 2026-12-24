package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

var (
	chownPath   = os.Chown
	lstatPath   = os.Lstat
	removePath  = os.Remove
	lookupUser  = user.Lookup
	lookupGroup = user.LookupGroup
)

// maxLinuxID is the largest valid Linux uid_t/gid_t; 4294967295 is the
// reserved all-ones value.
const maxLinuxID = 4294967294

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
	flags := newFSFlagSet("chmod", "<octal-mode|go-w|a+x> <path>...", stderr)
	arguments, code, ok := parseFSFlags(flags, args, stderr)
	if !ok {
		return code
	}
	if len(arguments) < 2 {
		return invalidFSRequest(stderr)
	}
	paths := arguments[1:]
	if slices.Contains(paths, "") {
		return invalidFSRequest(stderr)
	}
	var firstErr error
	switch arguments[0] {
	case "go-w":
		for _, path := range paths {
			firstErr = keepFirstError(firstErr, clearGroupOtherWrite(path))
		}
	case "a+x":
		for _, path := range paths {
			firstErr = keepFirstError(firstErr, addAllExecute(path))
		}
	default:
		mode, valid := parseFSMode(arguments[0])
		if !valid {
			return invalidFSRequest(stderr)
		}
		for _, path := range paths {
			firstErr = keepFirstError(firstErr, os.Chmod(path, mode))
		}
	}
	if firstErr != nil {
		return reportFSFailure(stderr, "chmod", firstErr)
	}
	return exitOK
}

// clearGroupOtherWrite removes the group and other write bits while keeping
// the path's remaining mode bits, so shared directories can be made
// non-writable by the runtime user without widening their access.
func clearGroupOtherWrite(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.Chmod(path, info.Mode()&^0o022)
}

// addAllExecute adds the owner, group, and other execute bits while keeping the
// path's remaining mode bits, so a restrictive ancestor stays traversable
// without gaining write permission.
func addAllExecute(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.Chmod(path, info.Mode()|0o111)
}

func parseFSMode(raw string) (os.FileMode, bool) {
	value, err := strconv.ParseUint(raw, 8, 0)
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
		firstErr = keepFirstError(firstErr, chownTree(resolvedUID, resolvedGID, *recursive, path))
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
	userPart, groupPart, _ := strings.Cut(raw, ":")
	if userPart == "" || groupPart == "" || strings.Contains(groupPart, ":") {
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
	if isUnsignedDecimal(userPart) {
		return 0, errors.New("invalid user id")
	}
	account, err := lookupUser(userPart)
	if err != nil {
		return 0, err
	}
	id, ok := parseNumericID(account.Uid)
	if !ok {
		return 0, errors.New("invalid user id")
	}
	return id, nil
}

func resolveGroupID(groupPart string) (int, error) {
	if id, ok := parseNumericID(groupPart); ok {
		return id, nil
	}
	if isUnsignedDecimal(groupPart) {
		return 0, errors.New("invalid group id")
	}
	group, err := lookupGroup(groupPart)
	if err != nil {
		return 0, err
	}
	id, ok := parseNumericID(group.Gid)
	if !ok {
		return 0, errors.New("invalid group id")
	}
	return id, nil
}

func isUnsignedDecimal(raw string) bool {
	if raw == "" {
		return false
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return true
}

func parseNumericID(raw string) (int, bool) {
	if !isUnsignedDecimal(raw) {
		return 0, false
	}
	// Digits only, so Atoi can fail only on range, where it returns the
	// maximum int, which the bound below rejects.
	id, _ := strconv.Atoi(raw)
	if id > maxLinuxID {
		return 0, false
	}
	return id, true
}

func chownTree(uid, gid int, recursive bool, path string) error {
	if !recursive {
		return chownPath(path, uid, gid)
	}
	return chownTreeRecursive(uid, gid, path)
}

// keepFirstError returns first when it already holds an error, otherwise
// candidate, so a loop reports the first failure it met.
func keepFirstError(first, candidate error) error {
	if first != nil {
		return first
	}
	return candidate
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
		firstErr = keepFirstError(firstErr, os.MkdirAll(path, 0o755))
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
	info, err := lstatPath(link)
	if err == nil {
		if info.IsDir() {
			return &os.PathError{Op: "symlink", Path: link, Err: syscall.EISDIR}
		}
		if removeErr := removePath(link); removeErr != nil {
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
