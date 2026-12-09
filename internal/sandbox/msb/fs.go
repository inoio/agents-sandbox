package msb

import (
	"context"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"
)

// SandboxFS is the subset of the sandbox filesystem operations used by the launcher.
type SandboxFS interface {
	Exists(ctx context.Context, path string) (bool, error)
	ReadString(ctx context.Context, path string) (string, error)
	Mkdir(ctx context.Context, path string) error
	Write(ctx context.Context, path string, data []byte) error
	Read(ctx context.Context, path string) ([]byte, error)
	List(ctx context.Context, path string) ([]FsEntry, error)
	Remove(ctx context.Context, path string) error
	// RemoveDir removes a directory and everything under it.
	RemoveDir(ctx context.Context, path string) error
	// Rename renames (or moves) a file or directory within the sandbox.
	Rename(ctx context.Context, source, destination string) error
	// CopyFromHost copies a single host file into the sandbox. It does not create
	// a missing parent directory, so a caller writing to a nested guest path
	// Mkdirs that parent first.
	CopyFromHost(ctx context.Context, hostPath, guestPath string) error
	// CopyToHost copies a single sandbox file to the host.
	CopyToHost(ctx context.Context, guestPath, hostPath string) error
}

// realSandboxFS adapts *msbSdk.SandboxFSOps to SandboxFS so the seam's
// filesystem surface is implemented by a launcher type, not the SDK type. The
// simple read/write operations are promoted from the embedded SDK filesystem;
// List projects its entries and the two transfer methods delegate explicitly,
// so each is unit-testable without the native library.
type realSandboxFS struct {
	*msbSdk.SandboxFSOps
}

// The delegation targets are package-level seams (method expressions) so the
// thin adapter is unit-testable without a live VM.
var (
	realSandboxFSList         = (*msbSdk.SandboxFSOps).List
	realSandboxFSCopyFromHost = (*msbSdk.SandboxFSOps).CopyFromHost
	realSandboxFSCopyToHost   = (*msbSdk.SandboxFSOps).CopyToHost
)

// List projects the SDK's listing entries onto the launcher-owned FsEntry, whose
// Kind is a string rather than the SDK enum.
func (f realSandboxFS) List(ctx context.Context, path string) ([]FsEntry, error) {
	entries, err := realSandboxFSList(f.SandboxFSOps, ctx, path)
	if err != nil {
		return nil, err
	}
	return fsEntriesFrom(entries), nil
}

func (f realSandboxFS) CopyFromHost(ctx context.Context, hostPath, guestPath string) error {
	return realSandboxFSCopyFromHost(f.SandboxFSOps, ctx, hostPath, guestPath)
}

func (f realSandboxFS) CopyToHost(ctx context.Context, guestPath, hostPath string) error {
	return realSandboxFSCopyToHost(f.SandboxFSOps, ctx, guestPath, hostPath)
}
